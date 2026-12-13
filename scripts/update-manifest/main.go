// Command update-manifest updates mygo-plugin.json (desktop), Swift Package.swift
// (iOS), and Gradle build.gradle.kts (Android) with SHA-256 checksums and
// immutable release asset URLs for built libmpv binaries.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/egoist/mygo/ffi"
)

type manifest struct {
	Libraries []library `json:"libraries"`
}

type library struct {
	Name    string          `json:"name"`
	Release string          `json:"release,omitempty"`
	Files   map[string]file `json:"files,omitempty"`
}

type file struct {
	Name   string `json:"name"`
	URL    string `json:"url,omitempty"`
	SHA256 string `json:"sha256"`
}

type kvFlag map[string]string

func (f kvFlag) String() string { return fmt.Sprintf("%v", map[string]string(f)) }

func (f kvFlag) Set(v string) error {
	k, val, ok := strings.Cut(v, "=")
	if !ok || strings.TrimSpace(k) == "" || strings.TrimSpace(val) == "" {
		return fmt.Errorf("invalid mapping %q: want <key>=<path>", v)
	}
	f[strings.TrimSpace(k)] = strings.TrimSpace(val)
	return nil
}

type mobileOptions struct {
	IOSXCFramework   string
	SwiftPackagePath string
	AndroidFiles     map[string]string
	GradleFilePath   string
}

func main() {
	manifestPath := flag.String("manifest", "internal/desktopmpv/mygo-plugin.json", "path to desktop mygo-plugin.json")
	releaseURL := flag.String("release", "", "base GitHub release download URL (https://github.com/<owner>/<repo>/releases/download/<tag>)")
	outDir := flag.String("out", "dist/release", "output directory for SHA-256 named release assets")
	libName := flag.String("name", "mpv", "library name in mygo-plugin.json")
	inputs := make(kvFlag)
	flag.Var(inputs, "file", "built desktop library mapping <goos>-<goarch>=<path> (repeatable)")

	iosXCFramework := flag.String("ios-xcframework", "", "built iOS Libmpv.xcframework.zip path")
	swiftPackage := flag.String("swift-package", "internal/mobilempv/swift/Package.swift", "path to iOS Swift Package.swift")
	androidInputs := make(kvFlag)
	flag.Var(androidInputs, "android-file", "built Android library mapping <abi>=<path> (e.g. arm64-v8a=dist/libmpv-android-arm64.so)")
	gradleFile := flag.String("gradle-file", "internal/mobilempv/kotlin/build.gradle.kts", "path to Android Gradle build.gradle.kts")
	flag.Parse()

	if len(inputs) == 0 && *iosXCFramework == "" && len(androidInputs) == 0 {
		fmt.Fprintln(os.Stderr, "update-manifest: at least one -file, -ios-xcframework, or -android-file is required")
		os.Exit(2)
	}
	mob := mobileOptions{
		IOSXCFramework:   strings.TrimSpace(*iosXCFramework),
		SwiftPackagePath: strings.TrimSpace(*swiftPackage),
		AndroidFiles:     androidInputs,
		GradleFilePath:   strings.TrimSpace(*gradleFile),
	}
	if err := runWithMobile(*manifestPath, *libName, *releaseURL, *outDir, inputs, mob); err != nil {
		fmt.Fprintf(os.Stderr, "update-manifest: %v\n", err)
		os.Exit(1)
	}
}

func run(manifestPath, libName, releaseURL, outDir string, inputs map[string]string) error {
	return runWithMobile(manifestPath, libName, releaseURL, outDir, inputs, mobileOptions{})
}

func runWithMobile(manifestPath, libName, releaseURL, outDir string, inputs map[string]string, mob mobileOptions) error {
	var m manifest
	if raw, err := os.ReadFile(manifestPath); err == nil {
		if err := json.Unmarshal(raw, &m); err != nil {
			return fmt.Errorf("parse %s: %w", manifestPath, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	idx := -1
	for i := range m.Libraries {
		if m.Libraries[i].Name == libName {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.Libraries = append(m.Libraries, library{Name: libName})
		idx = len(m.Libraries) - 1
	}

	lib := &m.Libraries[idx]
	if releaseURL != "" {
		lib.Release = strings.TrimSuffix(releaseURL, "/")
	}
	effectiveRelease := lib.Release
	if lib.Files == nil {
		lib.Files = map[string]file{}
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}

	if len(inputs) > 0 {
		for target, src := range inputs {
			goos, goarch, ok := strings.Cut(target, "-")
			if !ok || goos == "" || goarch == "" {
				return fmt.Errorf("invalid target %q: want <goos>-<goarch>", target)
			}
			sum, err := sha256File(src)
			if err != nil {
				return fmt.Errorf("hash %s: %w", src, err)
			}
			inAppName, ext, err := platformLibraryName(libName, goos)
			if err != nil {
				return err
			}
			assetPrefix := strings.TrimSuffix(inAppName, ext)
			assetName := fmt.Sprintf("%s-%s-%s-%s%s", assetPrefix, goos, goarch, sum[:12], ext)
			assetPath := filepath.Join(outDir, assetName)
			if err := copyFile(src, assetPath); err != nil {
				return fmt.Errorf("copy %s -> %s: %w", src, assetPath, err)
			}

			entry := file{
				Name:   inAppName,
				SHA256: sum,
			}
			if effectiveRelease != "" {
				entry.URL = effectiveRelease + "/" + assetName
			}
			lib.Files[target] = entry
			fmt.Printf("prepared %s -> %s (sha256=%s)\n", target, assetPath, sum)
		}

		out, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			return err
		}
		out = append(out, '\n')

		// Validate generated manifest directly against mygo/ffi parser.
		checkLib := ffi.New(libName, out)
		if checkLib.Name() != libName {
			return fmt.Errorf("ffi manifest check failed for %q", libName)
		}
		if _, err := checkLib.Path(); err != nil {
			msg := err.Error()
			if strings.Contains(msg, "invalid") || strings.Contains(msg, "names no library") {
				return fmt.Errorf("generated manifest rejected by mygo/ffi: %w", err)
			}
		}

		if err := os.WriteFile(manifestPath, out, 0o644); err != nil {
			return err
		}
		fmt.Printf("updated %s\n", manifestPath)
	}

	if mob.IOSXCFramework != "" {
		if err := updateIOSPackage(mob.SwiftPackagePath, mob.IOSXCFramework, effectiveRelease, outDir); err != nil {
			return err
		}
	}

	if len(mob.AndroidFiles) > 0 {
		if err := updateAndroidGradle(mob.GradleFilePath, mob.AndroidFiles, effectiveRelease, outDir); err != nil {
			return err
		}
	}

	return nil
}

func updateIOSPackage(pkgPath, srcZip, releaseURL, outDir string) error {
	if pkgPath == "" {
		return errors.New("empty -swift-package path")
	}
	if releaseURL == "" {
		return errors.New("-release is required when updating iOS xcframework")
	}
	sum, err := sha256File(srcZip)
	if err != nil {
		return fmt.Errorf("hash %s: %w", srcZip, err)
	}
	assetName := fmt.Sprintf("Libmpv-ios-%s.xcframework.zip", sum[:12])
	assetPath := filepath.Join(outDir, assetName)
	if err := copyFile(srcZip, assetPath); err != nil {
		return fmt.Errorf("copy %s -> %s: %w", srcZip, assetPath, err)
	}
	assetURL := strings.TrimSuffix(releaseURL, "/") + "/" + assetName

	raw, err := os.ReadFile(pkgPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", pkgPath, err)
	}
	text := string(raw)

	urlRe := regexp.MustCompile(`(?m)^let libmpvXCFrameworkURL = ".*"$`)
	sumRe := regexp.MustCompile(`(?m)^let libmpvXCFrameworkChecksum = ".*"$`)
	if !urlRe.MatchString(text) || !sumRe.MatchString(text) {
		return fmt.Errorf("%s missing libmpvXCFrameworkURL or libmpvXCFrameworkChecksum constants", pkgPath)
	}
	text = urlRe.ReplaceAllString(text, fmt.Sprintf(`let libmpvXCFrameworkURL = %q`, assetURL))
	text = sumRe.ReplaceAllString(text, fmt.Sprintf(`let libmpvXCFrameworkChecksum = %q`, sum))

	if err := os.WriteFile(pkgPath, []byte(text), 0o644); err != nil {
		return err
	}
	fmt.Printf("prepared ios-xcframework -> %s (sha256=%s)\n", assetPath, sum)
	fmt.Printf("updated %s\n", pkgPath)
	return nil
}

func updateAndroidGradle(gradlePath string, files map[string]string, releaseURL, outDir string) error {
	if gradlePath == "" {
		return errors.New("empty -gradle-file path")
	}
	if releaseURL == "" {
		return errors.New("-release is required when updating Android libraries")
	}
	raw, err := os.ReadFile(gradlePath)
	if err != nil {
		return fmt.Errorf("read %s: %w", gradlePath, err)
	}
	text := string(raw)

	for abi, src := range files {
		goarch, err := androidABIToGOARCH(abi)
		if err != nil {
			return err
		}
		sum, err := sha256File(src)
		if err != nil {
			return fmt.Errorf("hash %s: %w", src, err)
		}
		assetName := fmt.Sprintf("libmpv-android-%s-%s.so", goarch, sum[:12])
		assetPath := filepath.Join(outDir, assetName)
		if err := copyFile(src, assetPath); err != nil {
			return fmt.Errorf("copy %s -> %s: %w", src, assetPath, err)
		}
		assetURL := strings.TrimSuffix(releaseURL, "/") + "/" + assetName

		pat := fmt.Sprintf(`(?s)"%s"\s+to\s+\(\s*"[^"]*"\s+to\s+"[^"]*"\s*,?\s*\)`, regexp.QuoteMeta(abi))
		re := regexp.MustCompile(pat)
		if !re.MatchString(text) {
			return fmt.Errorf("%s missing libmpvAndroidAssets entry for ABI %q", gradlePath, abi)
		}
		replacement := fmt.Sprintf("%q to (\n        %q to\n            %q\n        )", abi, assetURL, sum)
		text = re.ReplaceAllString(text, replacement)
		fmt.Printf("prepared android-%s (%s) -> %s (sha256=%s)\n", goarch, abi, assetPath, sum)
	}

	if err := os.WriteFile(gradlePath, []byte(text), 0o644); err != nil {
		return err
	}
	fmt.Printf("updated %s\n", gradlePath)
	return nil
}

func androidABIToGOARCH(abi string) (string, error) {
	switch abi {
	case "arm64-v8a":
		return "arm64", nil
	case "x86_64":
		return "amd64", nil
	default:
		return "", fmt.Errorf("unsupported Android ABI %q", abi)
	}
}

func platformLibraryName(name, goos string) (fileName, ext string, err error) {
	base := strings.TrimPrefix(name, "lib")
	switch goos {
	case "darwin":
		return "lib" + base + ".dylib", ".dylib", nil
	case "linux":
		return "lib" + base + ".so", ".so", nil
	case "windows":
		if base == "mpv" {
			return "mpv-2.dll", ".dll", nil
		}
		return base + ".dll", ".dll", nil
	default:
		return "", "", fmt.Errorf("unsupported GOOS %q", goos)
	}
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

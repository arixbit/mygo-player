package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunUpdatesManifestAndCopiesAssets(t *testing.T) {
	tmp := t.TempDir()
	armSrc := filepath.Join(tmp, "arm64.dylib")
	amdSrc := filepath.Join(tmp, "amd64.dylib")
	winAmdSrc := filepath.Join(tmp, "mpv-2-amd64.dll")
	winArmSrc := filepath.Join(tmp, "mpv-2-arm64.dll")
	linuxAmdSrc := filepath.Join(tmp, "linux-amd64.so")
	linuxArmSrc := filepath.Join(tmp, "linux-arm64.so")
	for p, data := range map[string]string{
		armSrc:      "fake-arm64-dylib",
		amdSrc:      "fake-amd64-dylib",
		winAmdSrc:   "fake-windows-amd64-dll",
		winArmSrc:   "fake-windows-arm64-dll",
		linuxAmdSrc: "fake-linux-amd64-so",
		linuxArmSrc: "fake-linux-arm64-so",
	} {
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	manifestPath := filepath.Join(tmp, "mygo-plugin.json")
	outDir := filepath.Join(tmp, "release")
	release := "https://github.com/arixbit/mygo-player/releases/download/libmpv-v0.40.0"

	err := run(manifestPath, "mpv", release, outDir, map[string]string{
		"darwin-arm64": armSrc,
		"darwin-amd64": amdSrc,
	})
	if err != nil {
		t.Fatalf("run (darwin) failed: %v", err)
	}

	// Second incremental run adds windows targets while preserving darwin entries.
	err = run(manifestPath, "mpv", release, outDir, map[string]string{
		"windows-amd64": winAmdSrc,
		"windows-arm64": winArmSrc,
	})
	if err != nil {
		t.Fatalf("run (windows) failed: %v", err)
	}

	// Third incremental run adds linux targets while preserving darwin and windows entries.
	err = run(manifestPath, "mpv", release, outDir, map[string]string{
		"linux-amd64": linuxAmdSrc,
		"linux-arm64": linuxArmSrc,
	})
	if err != nil {
		t.Fatalf("run (linux) failed: %v", err)
	}

	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"source"`) {
		t.Fatalf("manifest should not emit unknown \"source\" key:\n%s", raw)
	}
	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Libraries) != 1 || m.Libraries[0].Name != "mpv" || m.Libraries[0].Release != release {
		t.Fatalf("unexpected manifest: %+v", m)
	}
	for _, tc := range []struct {
		target string
		name   string
		prefix string
		ext    string
	}{
		{"darwin-arm64", "libmpv.dylib", "libmpv", ".dylib"},
		{"darwin-amd64", "libmpv.dylib", "libmpv", ".dylib"},
		{"windows-amd64", "mpv-2.dll", "mpv-2", ".dll"},
		{"windows-arm64", "mpv-2.dll", "mpv-2", ".dll"},
		{"linux-amd64", "libmpv.so", "libmpv", ".so"},
		{"linux-arm64", "libmpv.so", "libmpv", ".so"},
	} {
		f, ok := m.Libraries[0].Files[tc.target]
		if !ok {
			t.Fatalf("missing target %s", tc.target)
		}
		if f.Name != tc.name {
			t.Fatalf("%s name = %q, want %s", tc.target, f.Name, tc.name)
		}
		if len(f.SHA256) != 64 {
			t.Fatalf("%s invalid sha256 %q", tc.target, f.SHA256)
		}
		wantURL := release + "/" + tc.prefix + "-" + tc.target + "-" + f.SHA256[:12] + tc.ext
		if f.URL != wantURL {
			t.Fatalf("%s url = %q, want %q", tc.target, f.URL, wantURL)
		}
		asset := filepath.Join(outDir, filepath.Base(f.URL))
		if _, err := os.Stat(asset); err != nil {
			t.Fatalf("expected asset %s: %v", asset, err)
		}
	}
}

func TestRunAcceptsMixedCaseManifestKeys(t *testing.T) {
	tmp := t.TempDir()
	manifestPath := filepath.Join(tmp, "mygo-plugin.json")
	input := filepath.Join(tmp, "linux-amd64.so")
	if err := os.WriteFile(input, []byte("new library"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MYGO_NATIVE_MPV", input)
	const release = "https://example.invalid/releases/download/native-mpv"
	original := `{"Libraries":[{
		"Name":"mpv", "Release":"` + release + `", "Files":{
			"darwin-arm64":{"Name":"libmpv.dylib","SHA256":"` + strings.Repeat("a", 64) + `"},
			"linux-amd64":{"Name":"libmpv.so","SHA256":"` + strings.Repeat("b", 64) + `"}
		}
	}]}`
	if err := os.WriteFile(manifestPath, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(manifestPath, "mpv", "", filepath.Join(tmp, "release"), map[string]string{
		"linux-amd64": input,
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var updated manifest
	if err := json.Unmarshal(raw, &updated); err != nil {
		t.Fatal(err)
	}
	if len(updated.Libraries) != 1 || updated.Libraries[0].Release != release {
		t.Fatalf("update lost the original library or release: %s", raw)
	}
	files := updated.Libraries[0].Files
	if unchanged := files["darwin-arm64"]; unchanged.Name != "libmpv.dylib" || unchanged.SHA256 != strings.Repeat("a", 64) {
		t.Fatalf("update lost the untouched target: %+v", unchanged)
	}
	sum, err := sha256File(input)
	if err != nil {
		t.Fatal(err)
	}
	want := file{
		Name:   "libmpv.so",
		URL:    release + "/libmpv-linux-amd64-" + sum[:12] + ".so",
		SHA256: sum,
	}
	if files["linux-amd64"] != want {
		t.Fatalf("updated target = %+v, want %+v", files["linux-amd64"], want)
	}
}

func TestRunWithMobileUpdatesSwiftAndGradle(t *testing.T) {
	tmp := t.TempDir()
	outDir := filepath.Join(tmp, "release")
	release := "https://github.com/arixbit/mygo-player/releases/download/native-mpv"

	iosZip := filepath.Join(tmp, "Libmpv-ios-xcframework.zip")
	androidArm := filepath.Join(tmp, "libmpv-android-arm64.so")
	androidAmd := filepath.Join(tmp, "libmpv-android-amd64.so")
	for p, data := range map[string]string{
		iosZip:     "fake-ios-xcframework-zip",
		androidArm: "fake-android-arm64-so",
		androidAmd: "fake-android-amd64-so",
	} {
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	swiftPkg := filepath.Join(tmp, "Package.swift")
	swiftInitial := `let libmpvXCFrameworkURL = "https://old.invalid/old.zip"
let libmpvXCFrameworkChecksum = "0000000000000000000000000000000000000000000000000000000000000000"
`
	if err := os.WriteFile(swiftPkg, []byte(swiftInitial), 0o644); err != nil {
		t.Fatal(err)
	}

	gradleFile := filepath.Join(tmp, "build.gradle.kts")
	gradleInitial := `val libmpvAndroidAssets: Map<String, Pair<String, String>> = mapOf(
    "arm64-v8a" to (
        "https://old.invalid/arm64.so" to
            "0000000000000000000000000000000000000000000000000000000000000000"
        ),
    "x86_64" to (
        "https://old.invalid/x86_64.so" to
            "0000000000000000000000000000000000000000000000000000000000000000"
        ),
)
`
	if err := os.WriteFile(gradleFile, []byte(gradleInitial), 0o644); err != nil {
		t.Fatal(err)
	}

	err := runWithMobile(filepath.Join(tmp, "mygo-plugin.json"), "mpv", release, outDir, nil, mobileOptions{
		IOSXCFramework:   iosZip,
		SwiftPackagePath: swiftPkg,
		AndroidFiles: map[string]string{
			"arm64-v8a": androidArm,
			"x86_64":    androidAmd,
		},
		GradleFilePath: gradleFile,
	})
	if err != nil {
		t.Fatalf("runWithMobile failed: %v", err)
	}

	iosSum, _ := sha256File(iosZip)
	armSum, _ := sha256File(androidArm)
	amdSum, _ := sha256File(androidAmd)

	swiftOut, _ := os.ReadFile(swiftPkg)
	wantIOSURL := release + "/Libmpv-ios-" + iosSum[:12] + ".xcframework.zip"
	if !strings.Contains(string(swiftOut), `let libmpvXCFrameworkURL = "`+wantIOSURL+`"`) ||
		!strings.Contains(string(swiftOut), `let libmpvXCFrameworkChecksum = "`+iosSum+`"`) {
		t.Fatalf("Package.swift not updated as expected:\n%s", swiftOut)
	}
	if _, err := os.Stat(filepath.Join(outDir, filepath.Base(wantIOSURL))); err != nil {
		t.Fatalf("missing copied iOS asset: %v", err)
	}

	gradleOut, _ := os.ReadFile(gradleFile)
	wantArmURL := release + "/libmpv-android-arm64-" + armSum[:12] + ".so"
	wantAmdURL := release + "/libmpv-android-amd64-" + amdSum[:12] + ".so"
	if !strings.Contains(string(gradleOut), wantArmURL) || !strings.Contains(string(gradleOut), armSum) ||
		!strings.Contains(string(gradleOut), wantAmdURL) || !strings.Contains(string(gradleOut), amdSum) {
		t.Fatalf("build.gradle.kts not updated as expected:\n%s", gradleOut)
	}
	for _, u := range []string{wantArmURL, wantAmdURL} {
		if _, err := os.Stat(filepath.Join(outDir, filepath.Base(u))); err != nil {
			t.Fatalf("missing copied Android asset %s: %v", u, err)
		}
	}
}

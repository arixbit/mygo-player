package player

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// SubtitleFontDownloadBytes is the size of the optional Noto Sans SC font,
// excluding its 4,301-byte SIL Open Font License.
const SubtitleFontDownloadBytes = 8331336

// Sans2.004 from the upstream notofonts/noto-cjk repository.
const subtitleFontOrigin = "https://raw.githubusercontent.com/notofonts/noto-cjk/523d033d6cb47f4a80c58a35753646f5c3608a78/"
const subtitleFontFamily = "Noto Sans SC"

type subtitleFontAsset struct {
	path, url, digest string
	size              int64
}

// Install the license before the font, outside the directory scanned by libass.
var subtitleFontAssets = [...]subtitleFontAsset{
	{"OFL.txt", subtitleFontOrigin + "LICENSE", "6a73f9541c2de74158c0e7cf6b0a58ef774f5a780bf191f2d7ec9cc53efe2bf2", 4301},
	{"fonts/NotoSansSC-Regular.otf", subtitleFontOrigin + "Sans/SubsetOTF/SC/NotoSansSC-Regular.otf", "faa6c9df652116dde789d351359f3d7e5d2285a2b2a1f04a2d7244df706d5ea9", SubtitleFontDownloadBytes},
}

var subtitleFontInstall = make(chan struct{}, 1)

func ensureSubtitleFont(ctx context.Context, cacheDir string) (dir, family string, err error) {
	return installSubtitleFont(ctx, cacheDir, http.DefaultClient, subtitleFontAssets[:])
}

func cachedSubtitleFont(ctx context.Context, cacheDir string) (dir, family string, ok bool) {
	root, err := subtitleFontRoot(cacheDir)
	if err != nil {
		return "", "", false
	}
	for _, asset := range subtitleFontAssets {
		if !asset.cached(ctx, root) {
			return "", "", false
		}
	}
	return filepath.Join(root, "fonts"), subtitleFontFamily, true
}

func subtitleFontRoot(cacheDir string) (string, error) {
	if cacheDir == "" {
		return "", errors.New("empty subtitle font cache directory")
	}
	return filepath.Abs(filepath.Join(cacheDir, "noto-sans-sc-2.004"))
}

func (a subtitleFontAsset) cached(ctx context.Context, root string) bool {
	if ctx.Err() != nil {
		return false
	}
	path := filepath.Join(root, a.path)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != a.size {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(file, a.size+1))
	return err == nil && n == a.size && hex.EncodeToString(hash.Sum(nil)) == a.digest && ctx.Err() == nil
}

func installSubtitleFont(ctx context.Context, cacheDir string, client *http.Client, assets []subtitleFontAsset) (dir, family string, err error) {
	root, err := subtitleFontRoot(cacheDir)
	if err != nil {
		return "", "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	select {
	case subtitleFontInstall <- struct{}{}:
		defer func() { <-subtitleFontInstall }()
	case <-ctx.Done():
		return "", "", ctx.Err()
	}
	for _, asset := range assets {
		if asset.cached(ctx, root) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		if err := asset.download(ctx, client, root); err != nil {
			return "", "", fmt.Errorf("cache subtitle font %s: %w", filepath.Base(asset.path), err)
		}
	}
	return filepath.Join(root, "fonts"), subtitleFontFamily, nil
}

func (a subtitleFontAsset) download(ctx context.Context, client *http.Client, root string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.url, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength >= 0 && resp.ContentLength != a.size {
		return fmt.Errorf("unexpected size %d, want %d", resp.ContentLength, a.size)
	}
	dest := filepath.Join(root, a.path)
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	// Keep partial files out of the scanned fonts directory. Renaming on the
	// same volume publishes only verified bytes, also across app processes.
	file, err := os.CreateTemp(root, ".download-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	hash := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(file, hash), io.LimitReader(resp.Body, a.size+1))
	closeErr := file.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if n != a.size || hex.EncodeToString(hash.Sum(nil)) != a.digest {
		return errors.New("content failed size or SHA-256 verification")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Rename(file.Name(), dest)
}

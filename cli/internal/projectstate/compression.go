package projectstate

import (
	"archive/zip"
	"path/filepath"
	"strings"
)

const (
	// CompressionAuto skips Deflate (zip.Store) for already-compressed archive/media formats
	// and uses flate.BestSpeed for compressible build outputs.
	CompressionAuto = "auto"
	// CompressionFast uses flate.BestSpeed for every entry.
	CompressionFast = "fast"
	// CompressionNone stores every entry uncompressed (zip.Store) for zero-CPU capture/restore
	// on local disk or fast same-region object stores.
	CompressionNone = "none"
)

// NormalizeCompressionMode validates and normalizes a compression mode string.
func NormalizeCompressionMode(mode string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", CompressionAuto:
		return CompressionAuto, true
	case CompressionFast:
		return CompressionFast, true
	case CompressionNone:
		return CompressionNone, true
	default:
		return "", false
	}
}

var preCompressedExtensions = map[string]bool{
	".jar":   true,
	".apk":   true,
	".aar":   true,
	".zip":   true,
	".gz":    true,
	".tgz":   true,
	".bz2":   true,
	".xz":    true,
	".zst":   true,
	".png":   true,
	".jpg":   true,
	".jpeg":  true,
	".webp":  true,
	".gif":   true,
	".woff":  true,
	".woff2": true,
	".mp4":   true,
	".mov":   true,
	".pdf":   true,
	".car":   true,
	".ap_":   true,
}

// zipMethodForFile picks zip.Store or zip.Deflate for relPath under the given compression mode.
func zipMethodForFile(relPath, compressionMode string) uint16 {
	switch strings.ToLower(strings.TrimSpace(compressionMode)) {
	case CompressionNone:
		return zip.Store
	case CompressionFast:
		return zip.Deflate
	default: // CompressionAuto
		ext := strings.ToLower(filepath.Ext(relPath))
		if preCompressedExtensions[ext] {
			return zip.Store
		}
		return zip.Deflate
	}
}

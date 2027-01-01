package imagefile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

func ContentType(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	}
	return ""
}

func IsOriginal(path string) bool {
	return !strings.HasSuffix(strings.ToLower(filepath.Base(path)), "_thumbnail.png") && ContentType(path) != ""
}

func Thumbnail(path string) string {
	return strings.TrimSuffix(path, filepath.Ext(path)) + "_thumbnail.png"
}

// Stage writes and closes a file in the destination directory before replacement.
// The caller owns the returned temporary file.
func Stage(path string, data []byte, mode os.FileMode) (string, error) {
	file, err := os.CreateTemp(filepath.Dir(path), ".image-*")
	if err != nil {
		return "", err
	}
	if err = file.Chmod(mode.Perm()); err == nil {
		_, err = file.Write(data)
	}
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		os.Remove(file.Name())
		return "", err
	}
	return file.Name(), nil
}

package workbuddy

import (
	"os"
)

// fileInfo is the minimal stat surface ReadImageFile needs.
type fileInfo struct {
	size    int64
	regular bool
}

func statFile(path string) (fileInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return fileInfo{}, err
	}
	return fileInfo{size: info.Size(), regular: info.Mode().IsRegular()}, nil
}

func readFileBytes(path string) ([]byte, error) {
	return os.ReadFile(path)
}

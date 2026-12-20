package golden

import (
	"os"
)

func readFileBytes(path string) ([]byte, error) {
	return os.ReadFile(path)
}

func statPath(path string) (os.FileInfo, error) {
	return os.Stat(path)
}

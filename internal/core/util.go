package core

import "os"

func removeFile(path string) error {
	return os.Remove(path)
}

func readFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

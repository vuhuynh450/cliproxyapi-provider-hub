package hub

import (
	"os"
	"sort"
	"time"
)

func removeFile(path string) error {
	return os.Remove(path)
}

func readFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

func writeFile0600(path string, data []byte) error {
	return os.WriteFile(path, data, 0o600)
}

func timeNow() time.Time {
	return time.Now().UTC()
}

func sortStrings(v []string) {
	sort.Strings(v)
}

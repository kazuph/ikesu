package config

import (
	"fmt"
	"io"
	"os"
)

// MaxConfigFileBytes bounds how much of config.toml is read. Real configs are
// a few KiB; the limit only stops a runaway or wrong file from stalling every
// reader (startup, live reload, settings save, migrate).
const MaxConfigFileBytes = 4 << 20

// readConfigFile reads path like os.ReadFile (a missing file still reports
// os.IsNotExist) but refuses files larger than MaxConfigFileBytes.
func readConfigFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxConfigFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxConfigFileBytes {
		return nil, fmt.Errorf("config file %s exceeds the %d MiB limit; it was not read", path, MaxConfigFileBytes>>20)
	}
	return data, nil
}

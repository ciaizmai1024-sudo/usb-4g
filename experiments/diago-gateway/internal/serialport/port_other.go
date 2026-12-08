//go:build !linux

package serialport

func Open(string, Options) (Port, error) { return nil, ErrUnsupported }

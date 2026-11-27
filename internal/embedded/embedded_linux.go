package embedded

import "errors"

// Server: a Linux binary does not carry other binaries (it installs itself).
func Server(arch string) ([]byte, error) {
	return nil, errors.New("install HOST runs from the laptop build (make install)")
}

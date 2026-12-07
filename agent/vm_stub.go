//go:build !darwin

package agent

// The non-macOS vmManager: without a Mac there is nothing to run jobs on,
// so this returns an error — except in fake mode (vm_fake.go), which tests
// and `-demo` enable explicitly.

import "fmt"

func newOSVMManager(tool string) (VMManager, error) {
	return nil, fmt.Errorf("this machine is not a Mac: tiny-ci agent needs macOS (Apple's container tool), or set TINY_CI_FAKE_VMS=1 for development")
}

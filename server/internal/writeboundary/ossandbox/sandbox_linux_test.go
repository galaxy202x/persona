//go:build linux

package ossandbox

import (
	"os"
	"slices"
	"testing"
)

func TestLandlockAppliesToProcessAndChild(t *testing.T) {
	if entry := slices.Index(os.Args, Command); entry >= 0 {
		t.Fatal(Run(os.Args[entry+1:]))
	}
	abi, err := landlockABI()
	if err != nil || abi < 3 {
		t.Skipf("requires Landlock ABI 3 or newer (ABI %d, %v)", abi, err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exerciseWriteSandbox(t, func(roots []string) ([]string, error) {
		prefix, err := Prefix(self, roots)
		if err != nil {
			return nil, err
		}
		return append([]string{self, "-test.run=^TestLandlockAppliesToProcessAndChild$", "--"}, prefix[1:]...), nil
	})
}

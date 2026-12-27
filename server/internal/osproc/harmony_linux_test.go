package osproc

import "testing"

func TestHarmonyKernel(t *testing.T) {
	for name, want := range map[string]bool{"HarmonyOS": true, "OpenHarmony": true, "Linux": false, "": false, "linux-OHOS": false} {
		if harmonyKernel(name) != want {
			t.Errorf("unexpected kernel classification for %q", name)
		}
	}
}

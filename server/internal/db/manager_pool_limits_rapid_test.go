package db

import (
	"fmt"
	"maps"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// Overrides are independent, but an invalid setting must reject the whole budget.
func TestRapidManagerPoolLimits(t *testing.T) {
	roles := []struct {
		name string
		role PoolRole
		base int32
	}{
		{"FOREGROUND", PoolForeground, 12}, {"BACKGROUND", PoolBackground, 6},
		{"CONTROL", PoolControl, 2}, {"LEASE", PoolLease, 1},
		{"EXTENSION", PoolExtension, 4}, {"SEND", PoolSend, 4},
	}
	rapid.Check(t, func(rt *rapid.T) {
		env := map[string]string{}
		lookup := func(key string) string { return env[key] }
		want := map[PoolRole]int32{}
		for _, r := range roles {
			key := "PERSONA_MANAGER_DB_" + r.name + "_CONNS"
			want[r.role] = r.base
			env[key] = " \t"
			if rapid.Bool().Draw(rt, r.name) {
				n := rapid.Int32Range(1, 2147483647).Draw(rt, key)
				env[key] = fmt.Sprintf(" %d\t", n)
				want[r.role] = n
			}
		}
		got, err := ManagerPoolLimitsFromLookup(lookup)
		if err != nil || !maps.Equal(got, want) {
			rt.Fatalf("limits = %v, %v; want %v", got, err, want)
		}
		key := "PERSONA_MANAGER_DB_" + rapid.SampledFrom(roles).Draw(rt, "bad role").name + "_CONNS"
		env[key] = rapid.SampledFrom([]string{"0", "-1", "1.5", "2147483648", "bad"}).Draw(rt, "invalid")
		got, err = ManagerPoolLimitsFromLookup(lookup)
		if err == nil || !strings.Contains(err.Error(), key) || len(got) != 0 {
			rt.Fatalf("invalid %s returned %v, %v", key, got, err)
		}
	})
}

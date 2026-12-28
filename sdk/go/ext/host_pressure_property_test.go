package ext

import (
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestReadPressureTierBoundaries(t *testing.T) {
	for _, tier := range []PressureTier{"l0", "L1 ", " L1", "L3", "L10", "L0\n"} {
		got, err := ReadPressure(Pressure{Tier: tier, Reasons: []string{"db_fg_wait"}, RetryAfterMS: 5000}, nil)
		want := Pressure{Tier: PressureL0, Reasons: []string{"db_fg_wait", PressureReasonUnknownTier}}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("tier %q: got %+v, %v; want %+v", tier, got, err, want)
		}
	}
	got, err := ReadPressure(Pressure{Tier: "L9", RetryAfterMS: 5000}, nil)
	if err != nil || got.Tier != PressureL0 || got.RetryAfterMS != 0 ||
		got.Reasons == nil || len(got.Reasons) != 1 || got.Reasons[0] != PressureReasonUnknownTier {
		t.Fatalf("unknown tier with nil reasons: %+v, %v", got, err)
	}

	got, err = ReadPressure(Pressure{Tier: "", Reasons: []string{"db_fg_wait"}, RetryAfterMS: 5000}, nil)
	if err != nil || got.Tier != PressureL0 || got.RetryAfterMS != 0 || !reflect.DeepEqual(got.Reasons, []string{"db_fg_wait"}) {
		t.Fatalf("empty tier: %+v, %v", got, err)
	}
	got, err = ReadPressure(Pressure{Tier: "", RetryAfterMS: 5000}, nil)
	if err != nil || got.Reasons == nil || len(got.Reasons) != 0 || got.RetryAfterMS != 0 {
		t.Fatalf("empty tier with nil reasons: %+v, %v", got, err)
	}

	for _, tc := range []struct {
		tier    PressureTier
		retry   int64
		reasons []string
	}{
		{PressureL0, 0, nil},
		{PressureL1, 2000, []string{"io_psi"}},
		{PressureL2, 15000, []string{"db_fg_wait", "load"}},
		{PressureL2, 0, nil},
	} {
		got, err := ReadPressure(Pressure{Tier: tc.tier, RetryAfterMS: tc.retry, Reasons: tc.reasons}, nil)
		wantReasons := tc.reasons
		if wantReasons == nil {
			wantReasons = []string{}
		}
		if err != nil || got.Tier != tc.tier || got.RetryAfterMS != tc.retry || !reflect.DeepEqual(got.Reasons, wantReasons) {
			t.Fatalf("known tier %q: %+v, %v", tc.tier, got, err)
		}
	}
}

func TestReadPressureErrorClassification(t *testing.T) {
	for _, code := range []string{wire.ErrorCodeUnknownMethod, "method_not_found"} {
		for _, wrap := range []bool{false, true} {
			var input error = &Error{Code: code, Message: "nope"}
			if wrap {
				input = fmt.Errorf("outer: %w", input)
			}
			got, err := ReadPressure(Pressure{Tier: PressureL2, Reasons: []string{"load"}, RetryAfterMS: 9000}, input)
			if err != nil || got.Tier != PressureL0 || got.RetryAfterMS != 0 ||
				!reflect.DeepEqual(got.Reasons, []string{PressureReasonUnsupported}) {
				t.Fatalf("code %q wrap=%v: %+v, %v", code, wrap, got, err)
			}
		}
	}

	timeout := &Error{Code: "timeout", Message: "slow"}
	for _, input := range []error{
		timeout,
		fmt.Errorf("outer: %w", timeout),
		errors.New("plain failure"),
		fmt.Errorf("outer: %w", errors.New("wrapped plain failure")),
		errors.New("unknown_method"), // message text alone is not the protocol code
	} {
		got, err := ReadPressure(Pressure{Tier: PressureL2, Reasons: []string{"load"}, RetryAfterMS: 9000}, input)
		if err == nil || !errors.Is(err, input) {
			t.Fatalf("input %v: err = %v, want the same error", input, err)
		}
		if got.Tier != PressureL0 || got.RetryAfterMS != 0 || got.Reasons == nil || len(got.Reasons) != 0 {
			t.Fatalf("input %v: pressure = %+v, want L0 with empty non-nil reasons", input, got)
		}
	}
}

// TestReadPressureBoundedProperty checks ReadPressure invariants against a model
// over random tiers, reasons, retry delays and error shapes across many seeds.
func TestReadPressureBoundedProperty(t *testing.T) {
	const seeds = 16
	const iterations = 50
	tiers := []PressureTier{PressureL0, PressureL1, PressureL2, "", "L3", "l1", "L1 ", "x9"}
	reasonsPool := []string{"db_fg_wait", "io_psi", "load", "unknown_tier", "", "x"}
	retries := []int64{0, 1, 2000, 15000, -5}
	var knownTiers, emptyTier, unknownTier, unsupported, otherError, plainError, nilReasons, nonNilReasons int
	for seed := int64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewSource(seed))
		for iter := 0; iter < iterations; iter++ {
			tier := tiers[rng.Intn(len(tiers))]
			var reasons []string
			if rng.Intn(3) != 0 {
				reasons = make([]string, rng.Intn(4))
				for i := range reasons {
					reasons[i] = reasonsPool[rng.Intn(len(reasonsPool))]
				}
			}
			retry := retries[rng.Intn(len(retries))]

			var inputErr error
			kind := rng.Intn(8)
			switch kind {
			case 0:
				inputErr = &Error{Code: wire.ErrorCodeUnknownMethod, Message: "unknown"}
			case 1:
				inputErr = &Error{Code: "method_not_found", Message: "missing"}
			case 2:
				inputErr = fmt.Errorf("wrapped: %w", &Error{Code: wire.ErrorCodeUnknownMethod, Message: "unknown"})
			case 3:
				inputErr = fmt.Errorf("wrapped: %w", &Error{Code: "method_not_found", Message: "missing"})
			case 4:
				inputErr = &Error{Code: "timeout", Message: "slow"}
			case 5:
				inputErr = errors.New("unknown_method")
			case 6:
				inputErr = fmt.Errorf("wrapped: %w", errors.New("boom"))
			}

			got, gotErr := ReadPressure(Pressure{Tier: tier, Reasons: reasons, RetryAfterMS: retry}, inputErr)

			var remote *Error
			isUnsupported := inputErr != nil && errors.As(inputErr, &remote) &&
				(remote.Code == wire.ErrorCodeUnknownMethod || remote.Code == "method_not_found")
			var want Pressure
			var wantErr error
			switch {
			case isUnsupported:
				want = Pressure{Tier: PressureL0, Reasons: []string{PressureReasonUnsupported}}
				wantErr = nil
				unsupported++
			case inputErr != nil:
				want = Pressure{Tier: PressureL0, Reasons: []string{}}
				wantErr = inputErr
				if _, ok := inputErr.(*Error); ok {
					otherError++
				} else {
					plainError++
				}
			default:
				normalized := make([]string, len(reasons))
				copy(normalized, reasons)
				want = Pressure{Tier: tier, Reasons: normalized, RetryAfterMS: retry}
				switch tier {
				case PressureL0, PressureL1, PressureL2:
					knownTiers++
				case "":
					want.Tier, want.RetryAfterMS = PressureL0, 0
					emptyTier++
				default:
					want.Tier, want.RetryAfterMS = PressureL0, 0
					want.Reasons = append(want.Reasons, PressureReasonUnknownTier)
					unknownTier++
				}
			}
			if (gotErr == nil) != (wantErr == nil) {
				t.Fatalf("seed %d iter %d: err = %v, want %v", seed, iter, gotErr, wantErr)
			}
			if wantErr != nil && !errors.Is(gotErr, wantErr) {
				t.Fatalf("seed %d iter %d: err = %v, want %v", seed, iter, gotErr, wantErr)
			}
			if got.Reasons == nil {
				t.Fatalf("seed %d iter %d: Reasons is nil", seed, iter)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("seed %d iter %d: tier=%q reasons=%v retry=%d err=%v: got %+v, want %+v",
					seed, iter, tier, reasons, retry, inputErr, got, want)
			}
			if reasons == nil {
				nilReasons++
			} else {
				nonNilReasons++
			}
		}
	}
	for name, count := range map[string]int{
		"known tiers":       knownTiers,
		"empty tier":        emptyTier,
		"unknown tier":      unknownTier,
		"unsupported error": unsupported,
		"other coded error": otherError,
		"plain error":       plainError,
		"nil reasons":       nilReasons,
		"non-nil reasons":   nonNilReasons,
	} {
		if count == 0 {
			t.Fatalf("property test did not exercise %s", name)
		}
	}
}

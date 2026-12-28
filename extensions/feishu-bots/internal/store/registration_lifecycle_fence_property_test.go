package store

import (
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"
)

func TestRegistrationLifecycleFenceProperty(t *testing.T) {
	const (
		seedCount      = 16
		randomOps      = 8
		registrationID = "property-reg-bot"
	)
	for seed := int64(0); seed < seedCount; seed++ {
		seed := seed
		t.Run(fmt.Sprintf("seed_%02d", seed), func(t *testing.T) {
			st, err := Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			kr, err := NewKeyRing("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
			if err != nil {
				t.Fatal(err)
			}
			if err := st.SetKeyRing(kr); err != nil {
				t.Fatal(err)
			}
			bot, err := st.UpsertBot(BotConfig{ID: registrationID, Name: "Initial Bot"})
			if err != nil {
				t.Fatal(err)
			}

			model := struct {
				botExists    bool
				botUpdatedAt time.Time
				botAppID     string
				botAppSecret string
				pending      *PendingRegistration
				snapshots    []PendingRegistration
				seq          int
			}{
				botExists:    true,
				botUpdatedAt: bot.UpdatedAt,
			}
			baseTime := time.Unix(1_700_000_000, seed*1000).UTC()
			rng := rand.New(rand.NewSource(seed*104729 + 31))

			var (
				startSuccess         int
				startMissingRejected int
				deleteCount          int
				recreateCount        int
				saveCurrentSuccess   int
				staleSaveRejected    int
				applySuccess         int
				staleApplyRejected   int
				baseApplyRejected    int
				oldApplySuccess      int
				oldApplyRejected     int
				staleStartRejected   int
			)

			checkInvariant := func(op string) {
				t.Helper()
				gotBot, botOK := st.GetBot(registrationID)
				if botOK != model.botExists {
					t.Fatalf("seed %d op %s: bot existence = %v, want %v", seed, op, botOK, model.botExists)
				}
				gotReg, regOK := st.GetRegistration(registrationID)
				if regOK != (model.pending != nil) {
					t.Fatalf("seed %d op %s: registration existence = %v, want %v", seed, op, regOK, model.pending != nil)
				}
				if !model.botExists && regOK {
					t.Fatalf("seed %d op %s: registration exists without bot: %+v", seed, op, gotReg)
				}
				if model.pending != nil {
					if !gotReg.CreatedAt.Equal(model.pending.CreatedAt) || gotReg.LifecycleID != model.pending.LifecycleID {
						t.Fatalf("seed %d op %s: registration identity = (%v, %q), want (%v, %q)",
							seed, op, gotReg.CreatedAt, gotReg.LifecycleID, model.pending.CreatedAt, model.pending.LifecycleID)
					}
				}
				if model.botExists {
					if gotBot.AppID != model.botAppID || gotBot.AppSecret != model.botAppSecret {
						t.Fatalf("seed %d op %s: bot credentials = (%q, %q), want (%q, %q)",
							seed, op, gotBot.AppID, gotBot.AppSecret, model.botAppID, model.botAppSecret)
					}
				}
			}

			startRegistration := func() (PendingRegistration, error) {
				model.seq++
				base := strings.TrimSpace(model.botAppID)
				reg := PendingRegistration{
					BotID:       registrationID,
					Region:      "feishu",
					Status:      RegStatusPending,
					AppID:       fmt.Sprintf("cli_seed_%d_%d", seed, model.seq),
					AppSecret:   fmt.Sprintf("sec_seed_%d_%d", seed, model.seq),
					OwnerOpenID: fmt.Sprintf("ou_seed_%d_%d", seed, model.seq),
					BaseAppID:   &base,
					LifecycleID: fmt.Sprintf("rg_seed_%d_%d", seed, model.seq),
					CreatedAt:   baseTime.Add(time.Duration(model.seq) * time.Second),
				}
				saved, saveErr := st.SaveRegistrationForBot(reg, model.botUpdatedAt)
				if saveErr != nil {
					return PendingRegistration{}, saveErr
				}
				model.pending = &saved
				model.snapshots = append(model.snapshots, saved)
				return saved, nil
			}

			deleteBot := func() {
				deleted, deleteErr := st.DeleteBot(registrationID)
				if deleteErr != nil {
					t.Fatalf("seed %d delete: %v", seed, deleteErr)
				}
				if !deleted || !model.botExists {
					t.Fatalf("seed %d delete: deleted=%v existed=%v", seed, deleted, model.botExists)
				}
				model.botExists = false
				model.botUpdatedAt = time.Time{}
				model.botAppID = ""
				model.botAppSecret = ""
				model.pending = nil
				deleteCount++
			}

			recreateBot := func() {
				cfg, upsertErr := st.UpsertBot(BotConfig{ID: registrationID, Name: fmt.Sprintf("Recreated %d", model.seq)})
				if upsertErr != nil {
					t.Fatalf("seed %d recreate: %v", seed, upsertErr)
				}
				model.botExists = true
				model.botUpdatedAt = cfg.UpdatedAt
				model.botAppID = cfg.AppID
				model.botAppSecret = cfg.AppSecret
				recreateCount++
			}

			pickSnapshot := func() PendingRegistration {
				return model.snapshots[rng.Intn(len(model.snapshots))]
			}

			snapshotCurrent := func(snap PendingRegistration) bool {
				if !model.botExists || model.pending == nil {
					return false
				}
				if !model.pending.CreatedAt.Equal(snap.CreatedAt) {
					return false
				}
				return snap.LifecycleID == "" || model.pending.LifecycleID == snap.LifecycleID
			}

			baseAppAllows := func(snap PendingRegistration) bool {
				if snap.BaseAppID == nil {
					return true
				}
				curApp := strings.TrimSpace(model.botAppID)
				targetApp := strings.TrimSpace(snap.AppID)
				alreadyApplied := curApp == targetApp && strings.TrimSpace(model.botAppSecret) == strings.TrimSpace(snap.AppSecret)
				return curApp == strings.TrimSpace(*snap.BaseAppID) || alreadyApplied
			}

			saveSnapshot := func() {
				snap := pickSnapshot()
				expectedOK := snapshotCurrent(snap)
				updated := snap
				updated.LastError = fmt.Sprintf("save_%d", rng.Intn(1000))
				saved, saveErr := st.SaveRegistrationIfCurrent(updated)
				if expectedOK {
					if saveErr != nil {
						t.Fatalf("seed %d saveSnapshot current failed: %v", seed, saveErr)
					}
					model.pending = &saved
					saveCurrentSuccess++
				} else {
					if !errors.Is(saveErr, ErrRegistrationStale) {
						t.Fatalf("seed %d saveSnapshot stale = %v, want ErrRegistrationStale", seed, saveErr)
					}
					staleSaveRejected++
				}
				checkInvariant("saveSnapshot")
			}

			applyFor := func(snap PendingRegistration) {
				expectedOK := snapshotCurrent(snap) && baseAppAllows(snap)
				cfg, applyErr := st.ApplyRegistrationCredentialsFor(snap, snap.Region)
				if expectedOK {
					if applyErr != nil {
						t.Fatalf("seed %d applyFor current failed: %v", seed, applyErr)
					}
					model.botAppID = cfg.AppID
					model.botAppSecret = cfg.AppSecret
					model.botUpdatedAt = cfg.UpdatedAt
					applySuccess++
				} else {
					if applyErr == nil {
						t.Fatalf("seed %d applyFor stale snapshot %+v succeeded", seed, snap)
					}
					if errors.Is(applyErr, ErrRegistrationStale) {
						staleApplyRejected++
					} else if errors.Is(applyErr, ErrBotAppChanged) {
						baseApplyRejected++
					} else {
						t.Fatalf("seed %d applyFor unexpected error: %v", seed, applyErr)
					}
				}
				checkInvariant("applyFor")
			}

			applyOld := func(snap PendingRegistration) {
				fieldsMatch := model.botExists && model.pending != nil &&
					strings.TrimSpace(model.pending.AppID) == strings.TrimSpace(snap.AppID) &&
					strings.TrimSpace(model.pending.AppSecret) == strings.TrimSpace(snap.AppSecret) &&
					sameOptionalString(model.pending.BaseAppID, snap.BaseAppID)
				expectedOK := fieldsMatch && baseAppAllows(snap)
				cfg, applyErr := st.ApplyRegistrationCredentials(
					snap.BotID,
					snap.BaseAppID,
					snap.AppID,
					snap.AppSecret,
					snap.OwnerOpenID,
					snap.Region,
					snap.EnableMeeting,
				)
				if expectedOK {
					if applyErr != nil {
						t.Fatalf("seed %d applyOld current failed: %v", seed, applyErr)
					}
					model.botAppID = cfg.AppID
					model.botAppSecret = cfg.AppSecret
					model.botUpdatedAt = cfg.UpdatedAt
					oldApplySuccess++
				} else {
					if applyErr == nil {
						t.Fatalf("seed %d applyOld stale snapshot %+v succeeded", seed, snap)
					}
					if errors.Is(applyErr, ErrRegistrationStale) {
						oldApplyRejected++
					} else if !errors.Is(applyErr, ErrBotAppChanged) {
						t.Fatalf("seed %d applyOld unexpected error: %v", seed, applyErr)
					}
				}
				checkInvariant("applyOld")
			}

			startOnMissingBot := func() {
				model.seq++
				base := ""
				reg := PendingRegistration{
					BotID:       registrationID,
					Region:      "feishu",
					Status:      RegStatusPending,
					AppID:       fmt.Sprintf("cli_missing_%d_%d", seed, model.seq),
					AppSecret:   fmt.Sprintf("sec_missing_%d_%d", seed, model.seq),
					BaseAppID:   &base,
					LifecycleID: fmt.Sprintf("rg_missing_%d_%d", seed, model.seq),
					CreatedAt:   baseTime.Add(time.Duration(model.seq) * time.Second),
				}
				_, saveErr := st.SaveRegistrationForBot(reg, model.botUpdatedAt)
				if !errors.Is(saveErr, ErrRegistrationStale) {
					t.Fatalf("seed %d startOnMissingBot = %v, want ErrRegistrationStale", seed, saveErr)
				}
				startMissingRejected++
				checkInvariant("startOnMissingBot")
			}

			startWithStaleBotSnapshot := func() {
				if !model.botExists {
					startOnMissingBot()
					return
				}
				model.seq++
				base := strings.TrimSpace(model.botAppID)
				reg := PendingRegistration{
					BotID:       registrationID,
					Region:      "feishu",
					Status:      RegStatusPending,
					AppID:       fmt.Sprintf("cli_stale_%d_%d", seed, model.seq),
					AppSecret:   fmt.Sprintf("sec_stale_%d_%d", seed, model.seq),
					BaseAppID:   &base,
					LifecycleID: fmt.Sprintf("rg_stale_%d_%d", seed, model.seq),
					CreatedAt:   baseTime.Add(time.Duration(model.seq) * time.Second),
				}
				_, saveErr := st.SaveRegistrationForBot(reg, model.botUpdatedAt.Add(-time.Nanosecond))
				if !errors.Is(saveErr, ErrRegistrationStale) {
					t.Fatalf("seed %d startWithStaleBotSnapshot = %v, want ErrRegistrationStale", seed, saveErr)
				}
				staleStartRejected++
				checkInvariant("startWithStaleBotSnapshot")
			}

			startCurrent := func() {
				if !model.botExists {
					startOnMissingBot()
					return
				}
				if _, saveErr := startRegistration(); saveErr != nil {
					t.Fatalf("seed %d startCurrent: %v", seed, saveErr)
				}
				startSuccess++
				checkInvariant("startCurrent")
			}

			// Forced schedule guarantees every anti-vacuity coverage gate per seed.
			startCurrent()
			saveSnapshot()
			applyFor(model.snapshots[0])
			deleteBot()
			startOnMissingBot()
			recreateBot()
			oldSnapshot := model.snapshots[0]
			applyFor(oldSnapshot)
			applyOld(oldSnapshot)
			startCurrent()
			updatedOld := oldSnapshot
			updatedOld.LastError = "forced-stale"
			if _, saveErr := st.SaveRegistrationIfCurrent(updatedOld); !errors.Is(saveErr, ErrRegistrationStale) {
				t.Fatalf("seed %d forced stale save = %v, want ErrRegistrationStale", seed, saveErr)
			}
			staleSaveRejected++
			checkInvariant("forcedStaleSave")
			saveSnapshot()
			startWithStaleBotSnapshot()
			if model.pending != nil {
				applyOld(*model.pending)
				applyFor(*model.pending)
			}

			for i := 0; i < randomOps; i++ {
				switch rng.Intn(7) {
				case 0:
					startCurrent()
				case 1:
					if model.botExists {
						deleteBot()
						checkInvariant("deleteBot")
					}
				case 2:
					if !model.botExists {
						recreateBot()
						checkInvariant("recreateBot")
					}
				case 3:
					if len(model.snapshots) > 0 {
						saveSnapshot()
					}
				case 4:
					if len(model.snapshots) > 0 {
						applyFor(pickSnapshot())
					}
				case 5:
					if len(model.snapshots) > 0 {
						applyOld(pickSnapshot())
					}
				case 6:
					if model.botExists {
						startWithStaleBotSnapshot()
					}
				}
			}

			if startSuccess == 0 || startMissingRejected == 0 || deleteCount == 0 || recreateCount == 0 ||
				saveCurrentSuccess == 0 || staleSaveRejected == 0 || applySuccess == 0 ||
				staleApplyRejected == 0 || oldApplySuccess == 0 || oldApplyRejected == 0 ||
				staleStartRejected == 0 {
				t.Fatalf("seed %d: vacuous coverage start=%d startMissing=%d delete=%d recreate=%d saveCurrent=%d staleSave=%d apply=%d staleApply=%d oldApply=%d oldRejected=%d staleStart=%d baseRejected=%d",
					seed, startSuccess, startMissingRejected, deleteCount, recreateCount,
					saveCurrentSuccess, staleSaveRejected, applySuccess, staleApplyRejected,
					oldApplySuccess, oldApplyRejected, staleStartRejected, baseApplyRejected)
			}
		})
	}
}

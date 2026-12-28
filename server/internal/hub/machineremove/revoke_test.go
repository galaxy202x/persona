package machineremove

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

type fakeRevokePort struct {
	mu             sync.Mutex
	book           RevokeBook
	isCenter       bool
	primary        wireids.HubID
	uids           map[wireids.MachineID]devicewire.NodeUID
	creds          map[wireids.MachineID][]wireids.DeviceID
	connectors     map[wireids.MachineID]bool
	persisted      map[wireids.MachineID]RevocationRecord
	revokeErrs     map[wireids.MachineID]error
	unrevokeErrs   map[wireids.MachineID]error
	targets        []MemberRevokeTarget
	meshErrs       map[wireids.HubID]error
	meshCalls      []string
	revokedCreds   []wireids.DeviceID
	closedLinks    []wireids.MachineID
	retiredShare   []wireids.MachineID
	mgrNotified    []wireids.MachineID
	configPushes   int
	lastPushedUIDs []devicewire.NodeUID
	broadcasts     int
	audits         []string
}

func newFakeRevokePort() *fakeRevokePort {
	return &fakeRevokePort{
		isCenter:     true,
		uids:         map[wireids.MachineID]devicewire.NodeUID{},
		creds:        map[wireids.MachineID][]wireids.DeviceID{},
		connectors:   map[wireids.MachineID]bool{},
		persisted:    map[wireids.MachineID]RevocationRecord{},
		revokeErrs:   map[wireids.MachineID]error{},
		unrevokeErrs: map[wireids.MachineID]error{},
		meshErrs:     map[wireids.HubID]error{},
	}
}

func (f *fakeRevokePort) Book() *RevokeBook { return &f.book }
func (f *fakeRevokePort) ResolveUID(id wireids.MachineID) devicewire.NodeUID {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.uids[id]
}
func (f *fakeRevokePort) MachinesWithUID(uid devicewire.NodeUID) []wireids.MachineID {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []wireids.MachineID
	for id, u := range f.uids {
		if u == uid && uid != "" {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}
func (f *fakeRevokePort) PersistRevoke(_ context.Context, id wireids.MachineID, uid devicewire.NodeUID, reason, actor string) (RevocationRecord, []wireids.DeviceID, bool, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.revokeErrs[id]; err != nil {
		return RevocationRecord{}, nil, false, false, err
	}
	_, already := f.persisted[id]
	rec := RevocationRecord{MachineID: id, MachineUID: uid, Reason: reason, RevokedBy: actor, RevokedAt: time.Now().UTC()}
	f.persisted[id] = rec
	creds := f.creds[id]
	delete(f.creds, id)
	conn := f.connectors[id]
	delete(f.connectors, id)
	return rec, creds, conn, already, nil
}
func (f *fakeRevokePort) PersistUnrevoke(_ context.Context, id wireids.MachineID) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.unrevokeErrs[id]; err != nil {
		return false, err
	}
	_, ok := f.persisted[id]
	delete(f.persisted, id)
	return ok, nil
}
func (f *fakeRevokePort) RetireShare(_ context.Context, id wireids.MachineID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.retiredShare = append(f.retiredShare, id)
	return nil
}
func (f *fakeRevokePort) RevokeCredential(credID wireids.DeviceID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revokedCreds = append(f.revokedCreds, credID)
}
func (f *fakeRevokePort) CloseMachineLinks(id wireids.MachineID) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closedLinks = append(f.closedLinks, id)
	return 1
}
func (f *fakeRevokePort) NotifyManagersRevoke(_ context.Context, id wireids.MachineID, _ devicewire.NodeUID, _ string) {
	_, uids := f.book.Snapshot()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mgrNotified = append(f.mgrNotified, id)
	f.configPushes++
	f.lastPushedUIDs = uids
}
func (f *fakeRevokePort) PushDevicesConfig() {
	_, uids := f.book.Snapshot()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.configPushes++
	f.lastPushedUIDs = uids
}
func (f *fakeRevokePort) BroadcastChanged() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.broadcasts++
}
func (f *fakeRevokePort) Audit(_ context.Context, id wireids.MachineID, action, actor string, _ json.RawMessage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.audits = append(f.audits, string(id)+":"+action+":"+actor)
}
func (f *fakeRevokePort) Logf(string, ...any) {}
func (f *fakeRevokePort) IsCenter() bool      { return f.isCenter }
func (f *fakeRevokePort) Primary(hubID wireids.HubID) bool {
	return !f.isCenter && hubID == f.primary
}
func (f *fakeRevokePort) MemberTargets(wireids.MachineID) []MemberRevokeTarget {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.targets)
}
func (f *fakeRevokePort) CallMesh(_ context.Context, hubID wireids.HubID, method string, _ any, _ any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.meshCalls = append(f.meshCalls, string(hubID)+":"+method)
	return f.meshErrs[hubID]
}

func TestRevokeBookFailClosedOnLoadError(t *testing.T) {
	var b RevokeBook
	if b.IsRevoked("m1", "u1") {
		t.Fatal("fresh empty book should not report revoked")
	}
	if err := b.Load(nil, errors.New("db unavailable")); err == nil {
		t.Fatal("expected load error")
	}
	if !b.LoadFailed() {
		t.Fatal("expected LoadFailed() == true")
	}
	if !b.IsRevoked("any-machine", "") {
		t.Fatal("book must fail closed when startup DB load fails")
	}
	if err := b.Load([]RevocationRecord{{MachineID: "m1", MachineUID: "u1"}}, nil); err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	if b.LoadFailed() || !b.IsRevoked("m1", "") || !b.IsRevoked("other", "u1") || b.IsRevoked("other", "u2") {
		t.Fatal("unexpected blacklist state after reload")
	}
}

func TestRevokeMachineOfflineMemberDoesNotBlockCenter(t *testing.T) {
	p := newFakeRevokePort()
	p.uids["laptop"] = "uid-laptop"
	p.creds["laptop"] = []wireids.DeviceID{"dev-link-1"}
	p.connectors["laptop"] = true
	p.targets = []MemberRevokeTarget{
		{HubID: "member-online", MachineID: "laptop-m", Online: true},
		{HubID: "member-offline", MachineID: "laptop-off", Online: false},
		{HubID: "member-flaky", MachineID: "laptop-flaky", Online: true},
	}
	p.meshErrs["member-flaky"] = errors.New("dial timeout")

	res, err := RevokeMachine(t.Context(), p, "laptop", "", "compromised", "admin", "admin")
	if err != nil {
		t.Fatalf("RevokeMachine failed despite best-effort mesh policy: %v", err)
	}
	if res.CredentialsRevoked != 1 || !res.ConnectorRevoked {
		t.Fatalf("unexpected creds/connector revocation counts: %+v", res)
	}
	if !slices.Equal(res.MembersNotified, []wireids.HubID{"member-online"}) {
		t.Fatalf("MembersNotified = %v, want [member-online]", res.MembersNotified)
	}
	if !slices.Equal(res.MembersDeferred, []wireids.HubID{"member-flaky", "member-offline"}) {
		t.Fatalf("MembersDeferred = %v, want [member-flaky member-offline]", res.MembersDeferred)
	}
	if !p.Book().IsRevoked("laptop", "") || !p.Book().IsRevoked("different-id", "uid-laptop") {
		t.Fatal("center blacklist missing revoked id or uid")
	}
	if !slices.Contains(p.revokedCreds, wireids.DeviceID("dev-link-1")) {
		t.Fatalf("expected dev-link-1 revoked, got %v", p.revokedCreds)
	}
	if !slices.Contains(p.closedLinks, wireids.MachineID("laptop")) {
		t.Fatalf("expected active links closed, got %v", p.closedLinks)
	}
	if !slices.Contains(p.mgrNotified, wireids.MachineID("laptop")) {
		t.Fatalf("expected manager notified immediately, got %v", p.mgrNotified)
	}
	if !slices.Contains(p.audits, "laptop:revoke:admin") {
		t.Fatalf("expected audit entry, got %v", p.audits)
	}
	// Offline member must not even be dialed.
	for _, call := range p.meshCalls {
		if call == "member-offline:machine.revoke" {
			t.Fatalf("offline member must not be called synchronously: %v", p.meshCalls)
		}
	}

	// Unrevoke removes blacklist row and requires re-pair.
	unres, err := UnrevokeMachine(t.Context(), p, "laptop", "admin", "admin")
	if err != nil || !unres.Unrevoked || !unres.RePairRequired {
		t.Fatalf("UnrevokeMachine = %+v err=%v", unres, err)
	}
	if p.Book().IsRevoked("laptop", "uid-laptop") {
		t.Fatal("expected unrevoked machine cleared from in-memory blacklist")
	}
	if len(p.creds["laptop"]) != 0 || p.connectors["laptop"] {
		t.Fatal("unrevoke must never resurrect old credentials")
	}
}

func TestSyncFromCenterReconcilesOfflineMember(t *testing.T) {
	member := newFakeRevokePort()
	member.isCenter = false
	member.primary = "hub-center"
	member.uids["local-alias"] = "uid-comp"
	member.creds["local-alias"] = []wireids.DeviceID{"member-link-1"}

	// Non-primary hub call rejected.
	if _, err := ServeRevoke(t.Context(), member, "hub-stranger", json.RawMessage(`{"machine_id":"local-alias"}`)); err == nil {
		t.Fatal("expected non-primary hub to be rejected")
	}

	// Member reconnects and receives center's hubRecord carrying revoked machine + UIDs (mapped and unseen).
	SyncFromCenter(t.Context(), member, 1, 2, []devicewire.RevokedNodeEntry{
		{MachineID: "center-id", MachineUID: "uid-comp", Aliases: []wireids.MachineID{"local-alias"}},
	}, []wireids.MachineID{"center-id"}, []devicewire.NodeUID{"uid-comp", "uid-unseen"})
	if !member.Book().IsRevoked("center-id", "") || !member.Book().IsRevoked("local-alias", "") || !member.Book().IsRevoked("", "uid-comp") || !member.Book().IsRevoked("", "uid-unseen") {
		t.Fatal("member failed to enforce center revocation sync by ID and UID")
	}
	// Verify Member persisted MachineUID on center-id so Member restart while offline from Center retains UID ban.
	if rec, ok := member.Book().Lookup("center-id"); !ok || rec.MachineUID != "uid-comp" {
		t.Fatalf("expected member persisted MachineUID on center-id, got %+v ok=%v", rec, ok)
	}
	if !slices.Contains(member.revokedCreds, wireids.DeviceID("member-link-1")) {
		t.Fatalf("expected member link token revoked on UID sync, got %v", member.revokedCreds)
	}

	// Out-of-order older hubRecord (epoch=1, rev=1 < current rev=2) MUST NOT undo newer revocations.
	SyncFromCenter(t.Context(), member, 1, 1, nil, nil, nil)
	if !member.Book().IsRevoked("center-id", "") || !member.Book().IsRevoked("local-alias", "") || !member.Book().IsRevoked("", "uid-comp") {
		t.Fatal("stale older hubRecord wrongly wiped revocations")
	}

	// Direct ServeRevoke at rev=2 sets directUnrevokeFloor=(1,2): a replay of rev=2 without "fresh-id" must NOT unrevoke it.
	if _, err := ServeRevoke(t.Context(), member, "hub-center", json.RawMessage(`{"machine_id":"fresh-id","machine_uid":"uid-fresh","reason":"urgent"}`)); err != nil {
		t.Fatalf("ServeRevoke: %v", err)
	}
	SyncFromCenter(t.Context(), member, 1, 2, nil, nil, nil)
	if !member.Book().IsRevoked("fresh-id", "uid-fresh") {
		t.Fatal("in-flight hubRecord at same (epoch,rev) undid fresh direct ServeRevoke")
	}

	// Center later unrevokes while member was offline; strictly newer hubRecord (epoch=1, rev=3) reconciles all center-originated rows and standalone UIDs.
	SyncFromCenter(t.Context(), member, 1, 3, nil, nil, nil)
	if member.Book().IsRevoked("center-id", "") || member.Book().IsRevoked("local-alias", "") || member.Book().IsRevoked("fresh-id", "uid-fresh") || member.Book().IsRevoked("", "uid-unseen") {
		t.Fatal("expected center-originated revocations cleared on newer unrevoke sync")
	}
}

func TestMultiAliasUnrevokeAndBookUIDUpdate(t *testing.T) {
	// 1. RevokeBook.Add prunes old byUID when MachineUID changes on an existing MachineID.
	var book RevokeBook
	book.Add(RevocationRecord{MachineID: "m1", MachineUID: "uid-old"})
	book.Add(RevocationRecord{MachineID: "m1", MachineUID: "uid-new"})
	if book.IsRevoked("", "uid-old") {
		t.Fatal("stale uid-old survived MachineUID update")
	}
	if !book.IsRevoked("m1", "uid-new") {
		t.Fatal("expected uid-new active")
	}

	// 2. UnrevokeMachine cleans up co-revoked alias rows sharing the same MachineUID so re-pairing is unblocked.
	p := newFakeRevokePort()
	p.isCenter = true
	p.uids["laptop-center"] = "uid-shared"
	p.uids["laptop-alias"] = "uid-shared"
	if _, err := RevokeMachine(t.Context(), p, "laptop-center", "", "compromised", "admin", "admin"); err != nil {
		t.Fatalf("RevokeMachine: %v", err)
	}
	if !p.Book().IsRevoked("laptop-center", "") || !p.Book().IsRevoked("laptop-alias", "") || !p.Book().IsRevoked("", "uid-shared") {
		t.Fatal("expected both center ID and alias ID revoked")
	}
	if _, err := UnrevokeMachine(t.Context(), p, "laptop-center", "admin", "admin"); err != nil {
		t.Fatalf("UnrevokeMachine: %v", err)
	}
	if p.Book().IsRevoked("laptop-center", "") || p.Book().IsRevoked("laptop-alias", "") || p.Book().IsRevoked("", "uid-shared") {
		t.Fatal("co-revoked alias row left uid-shared blocked after unrevoke")
	}

	// 3. ServeUnrevoke with OriginID + MachineUID clears all alias rows on Member too.
	member := newFakeRevokePort()
	member.isCenter = false
	member.primary = "hub-center"
	member.uids["m-local"] = "uid-m"
	member.uids["m-origin"] = "uid-m"
	if _, err := ServeRevoke(t.Context(), member, "hub-center", json.RawMessage(`{"machine_id":"m-local","origin_id":"m-origin","machine_uid":"uid-m"}`)); err != nil {
		t.Fatalf("ServeRevoke: %v", err)
	}
	if _, err := ServeUnrevoke(t.Context(), member, "hub-center", json.RawMessage(`{"machine_id":"m-local","origin_id":"m-origin","machine_uid":"uid-m"}`)); err != nil {
		t.Fatalf("ServeUnrevoke: %v", err)
	}
	if member.Book().IsRevoked("m-local", "") || member.Book().IsRevoked("m-origin", "") || member.Book().IsRevoked("", "uid-m") {
		t.Fatal("ServeUnrevoke left alias or UID revoked on member")
	}
}

func TestServeRevokeProtectsCoRevokedUIDAliasesFromSameVersionSync(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload string
	}{
		{
			name:    "explicit machine_uid",
			payload: `{"machine_id":"m-center","machine_uid":"uid-shared","reason":"compromised"}`,
		},
		{
			name:    "resolved machine_uid",
			payload: `{"machine_id":"m-center","reason":"compromised"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			member := newFakeRevokePort()
			member.isCenter = false
			member.primary = "hub-center"
			member.uids["m-center"] = "uid-shared"
			member.uids["m-alias"] = "uid-shared"

			// Establish baseline center sync version (epoch=1, rev=2) before direct revocation.
			SyncFromCenter(t.Context(), member, 1, 2, nil, nil, nil)

			if _, err := ServeRevoke(t.Context(), member, "hub-center", json.RawMessage(tc.payload)); err != nil {
				t.Fatalf("ServeRevoke: %v", err)
			}
			if !member.Book().IsRevoked("m-center", "") || !member.Book().IsRevoked("m-alias", "") || !member.Book().IsRevoked("", "uid-shared") {
				t.Fatal("expected ServeRevoke to revoke primary ID, local UID alias, and UID")
			}

			// Replay of the same center snapshot (1, 2) must not unrevoke the co-revoked alias or cascade-unrevoke the primary machine.
			SyncFromCenter(t.Context(), member, 1, 2, nil, nil, nil)
			if !member.Book().IsRevoked("m-center", "") || !member.Book().IsRevoked("m-alias", "") || !member.Book().IsRevoked("", "uid-shared") {
				t.Fatal("same-version SyncFromCenter unrevoked directly revoked machine or its local UID alias")
			}

			// Strictly newer snapshot (1, 3) from center without the machine must still reconcile and unrevoke both.
			SyncFromCenter(t.Context(), member, 1, 3, nil, nil, nil)
			if member.Book().IsRevoked("m-center", "") || member.Book().IsRevoked("m-alias", "") || member.Book().IsRevoked("", "uid-shared") {
				t.Fatal("newer SyncFromCenter failed to reconcile unrevocation")
			}
		})
	}
}

func TestServeUnrevokeAndUnrevokeMachineClearStandaloneUID(t *testing.T) {
	// 1. Member receives an unseen revoked UID from SyncFromCenter, then Center directly unrevokes it via ServeUnrevoke.
	member := newFakeRevokePort()
	member.isCenter = false
	member.primary = "hub-center"
	SyncFromCenter(t.Context(), member, 1, 1, nil, nil, []devicewire.NodeUID{"uid-unseen"})
	if !member.Book().IsRevoked("", "uid-unseen") {
		t.Fatal("expected standalone uid-unseen revoked after SyncFromCenter")
	}
	pushesBefore, broadcastsBefore := member.configPushes, member.broadcasts
	rawAns, err := ServeUnrevoke(t.Context(), member, "hub-center", json.RawMessage(`{"machine_id":"center-id","origin_id":"center-id","machine_uid":"uid-unseen"}`))
	if err != nil {
		t.Fatalf("ServeUnrevoke: %v", err)
	}
	ans, ok := rawAns.(meshUnrevokeAnswer)
	if !ok || !ans.Unrevoked {
		t.Fatalf("ServeUnrevoke answer = %#v, want Unrevoked=true", rawAns)
	}
	if member.Book().IsRevoked("", "uid-unseen") {
		t.Fatal("ServeUnrevoke left standalone uid-unseen revoked")
	}
	if member.configPushes <= pushesBefore || member.broadcasts <= broadcastsBefore {
		t.Fatalf("expected config push and broadcast on standalone UID unrevoke, got pushes %d->%d broadcasts %d->%d",
			pushesBefore, member.configPushes, broadcastsBefore, member.broadcasts)
	}

	// 2. UnrevokeMachine clears a standalone UID resolved via ResolveUID(id).
	p := newFakeRevokePort()
	p.uids["m-local"] = "uid-standalone"
	p.Book().AddUID("uid-standalone", "")
	res, err := UnrevokeMachine(t.Context(), p, "m-local", "admin", "admin")
	if err != nil {
		t.Fatalf("UnrevokeMachine: %v", err)
	}
	if !res.Unrevoked {
		t.Fatal("expected Unrevoked=true when standalone UID was cleared")
	}
	if p.Book().IsRevoked("", "uid-standalone") {
		t.Fatal("UnrevokeMachine left standalone uid-standalone revoked")
	}
}

func TestUnrevokeAliasPersistErrorPreservesInMemoryRevocationAndFloor(t *testing.T) {
	// 1. Center UnrevokeMachine must keep alias and shared UID revoked in memory when PersistUnrevoke fails for the alias.
	p := newFakeRevokePort()
	p.isCenter = true
	p.uids["m-primary"] = "uid-shared"
	p.uids["m-alias"] = "uid-shared"
	if _, err := RevokeMachine(t.Context(), p, "m-primary", "", "compromised", "admin", "admin"); err != nil {
		t.Fatalf("RevokeMachine: %v", err)
	}
	p.unrevokeErrs["m-alias"] = errors.New("db write failed")
	if _, err := UnrevokeMachine(t.Context(), p, "m-primary", "admin", "admin"); err != nil {
		t.Fatalf("UnrevokeMachine: %v", err)
	}
	if p.Book().IsRevoked("m-primary", "") {
		t.Fatal("expected m-primary unrevoked after PersistUnrevoke succeeded")
	}
	if !p.Book().IsRevoked("m-alias", "") || !p.Book().IsRevoked("", "uid-shared") {
		t.Fatal("failed alias PersistUnrevoke stripped m-alias or uid-shared from in-memory blacklist")
	}

	// 2. Member ServeUnrevoke must preserve directUnrevokeFloor for an alias whose unrevoke failed.
	member := newFakeRevokePort()
	member.isCenter = false
	member.primary = "hub-center"
	member.uids["m-primary"] = "uid-shared"
	member.uids["m-alias"] = "uid-shared"
	SyncFromCenter(t.Context(), member, 1, 2, nil, nil, nil)
	if _, err := ServeRevoke(t.Context(), member, "hub-center", json.RawMessage(`{"machine_id":"m-primary","machine_uid":"uid-shared","reason":"urgent"}`)); err != nil {
		t.Fatalf("ServeRevoke: %v", err)
	}
	member.unrevokeErrs["m-alias"] = errors.New("db write failed")
	if _, err := ServeUnrevoke(t.Context(), member, "hub-center", json.RawMessage(`{"machine_id":"m-primary","machine_uid":"uid-shared"}`)); err != nil {
		t.Fatalf("ServeUnrevoke: %v", err)
	}
	// Clear the DB error before the stale same-version snapshot arrives; the floor must protect m-alias.
	delete(member.unrevokeErrs, "m-alias")
	SyncFromCenter(t.Context(), member, 1, 2, nil, nil, nil)
	if !member.Book().IsRevoked("m-alias", "") || !member.Book().IsRevoked("", "uid-shared") {
		t.Fatal("same-version SyncFromCenter unrevoked alias whose ServeUnrevoke had failed")
	}

	// 3. Empty-stored-UID aliases with a standalone UID ban: failing to unrevoke m2 must retain the standalone UID ban
	//    so another ID presenting uid-shared cannot bypass the revocation in either UnrevokeMachine or ServeUnrevoke.
	pEmpty := newFakeRevokePort()
	pEmpty.isCenter = true
	pEmpty.Book().Add(RevocationRecord{MachineID: "m1"})
	pEmpty.Book().Add(RevocationRecord{MachineID: "m2"})
	pEmpty.Book().AddUID("uid-shared", "")
	pEmpty.uids["m1"] = "uid-shared"
	pEmpty.uids["m2"] = "uid-shared"
	pEmpty.unrevokeErrs["m2"] = errors.New("db write failed")
	if _, err := UnrevokeMachine(t.Context(), pEmpty, "m1", "admin", "admin"); err != nil {
		t.Fatalf("UnrevokeMachine(m1): %v", err)
	}
	if pEmpty.Book().IsRevoked("m1", "") {
		t.Fatal("expected m1 unrevoked after PersistUnrevoke succeeded")
	}
	if !pEmpty.Book().IsRevoked("m2", "") {
		t.Fatal("expected m2 to remain revoked after PersistUnrevoke failed")
	}
	if !pEmpty.Book().IsRevoked("m3-new", "uid-shared") {
		t.Fatal("UnrevokeMachine dropped standalone uid-shared ban while empty-UID alias m2 remained revoked")
	}
	// Once the transient DB error clears, retrying unrevoke for m2 clears both m2 and the standalone UID ban.
	delete(pEmpty.unrevokeErrs, "m2")
	if _, err := UnrevokeMachine(t.Context(), pEmpty, "m2", "admin", "admin"); err != nil {
		t.Fatalf("UnrevokeMachine(m2 retry): %v", err)
	}
	if pEmpty.Book().IsRevoked("m2", "") || pEmpty.Book().IsRevoked("m3-new", "uid-shared") {
		t.Fatal("expected m2 and standalone uid-shared to clear once all aliases unrevoked")
	}

	// 4. Member ServeUnrevoke with empty-stored-UID alias and standalone UID ban.
	memberEmpty := newFakeRevokePort()
	memberEmpty.isCenter = false
	memberEmpty.primary = "hub-center"
	memberEmpty.Book().Add(RevocationRecord{MachineID: "m1"})
	memberEmpty.Book().Add(RevocationRecord{MachineID: "m2"})
	memberEmpty.Book().AddUID("uid-shared", "")
	memberEmpty.uids["m2"] = "uid-shared"
	memberEmpty.unrevokeErrs["m2"] = errors.New("db write failed")
	if _, err := ServeUnrevoke(t.Context(), memberEmpty, "hub-center", json.RawMessage(`{"machine_id":"m1","origin_id":"m2","machine_uid":"uid-shared"}`)); err != nil {
		t.Fatalf("ServeUnrevoke: %v", err)
	}
	if !memberEmpty.Book().IsRevoked("m2", "") || !memberEmpty.Book().IsRevoked("m3-new", "uid-shared") {
		t.Fatal("ServeUnrevoke dropped standalone uid-shared ban while empty-UID alias m2 remained revoked")
	}

	// 5. Primary row owns MachineUID in byUID, while legacy alias m2 has empty stored MachineUID.
	//    Removing primary deletes byUID[uid]; when m2's PersistUnrevoke fails, the UID ban must be recreated
	//    as a standalone UID entry until m2 is also unrevoked.
	pMixed := newFakeRevokePort()
	pMixed.isCenter = true
	pMixed.Book().Add(RevocationRecord{MachineID: "m1", MachineUID: "uid-shared"})
	pMixed.Book().Add(RevocationRecord{MachineID: "m2"})
	pMixed.uids["m1"] = "uid-shared"
	pMixed.uids["m2"] = "uid-shared"
	pMixed.unrevokeErrs["m2"] = errors.New("db write failed")
	if _, err := UnrevokeMachine(t.Context(), pMixed, "m1", "admin", "admin"); err != nil {
		t.Fatalf("UnrevokeMachine(m1 mixed): %v", err)
	}
	if pMixed.Book().IsRevoked("m1", "") {
		t.Fatal("expected m1 unrevoked after PersistUnrevoke succeeded")
	}
	if !pMixed.Book().IsRevoked("m2", "") || !pMixed.Book().IsRevoked("m3-new", "uid-shared") {
		t.Fatal("UnrevokeMachine lost uid-shared ban after primary removal when empty-UID alias m2 failed to unrevoke")
	}
	delete(pMixed.unrevokeErrs, "m2")
	if _, err := UnrevokeMachine(t.Context(), pMixed, "m2", "admin", "admin"); err != nil {
		t.Fatalf("UnrevokeMachine(m2 mixed retry): %v", err)
	}
	if pMixed.Book().IsRevoked("m2", "") || pMixed.Book().IsRevoked("m3-new", "uid-shared") {
		t.Fatal("expected m2 and recreated standalone uid-shared ban to clear on retry")
	}

	// 6. Member ServeUnrevoke with primary owning MachineUID and unresolved empty-UID OriginID failing.
	memberMixed := newFakeRevokePort()
	memberMixed.isCenter = false
	memberMixed.primary = "hub-center"
	memberMixed.Book().Add(RevocationRecord{MachineID: "m1", MachineUID: "uid-shared"})
	memberMixed.Book().Add(RevocationRecord{MachineID: "m2"})
	memberMixed.unrevokeErrs["m2"] = errors.New("db write failed")
	if _, err := ServeUnrevoke(t.Context(), memberMixed, "hub-center", json.RawMessage(`{"machine_id":"m1","origin_id":"m2","machine_uid":"uid-shared"}`)); err != nil {
		t.Fatalf("ServeUnrevoke(mixed): %v", err)
	}
	if !memberMixed.Book().IsRevoked("m2", "") || !memberMixed.Book().IsRevoked("m3-new", "uid-shared") {
		t.Fatal("ServeUnrevoke lost uid-shared ban when empty-UID origin alias m2 failed to unrevoke")
	}
}

func TestRevokeBookLoadAndAddPreserveOwnedUIDAndPruneStaleUID(t *testing.T) {
	var b RevokeBook
	if err := b.Load([]RevocationRecord{
		{MachineID: "m1", MachineUID: "uid-old"},
		{MachineID: "m1", MachineUID: "uid-new"},
		{MachineID: "", MachineUID: "uid-new"},
	}, nil); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if b.IsRevoked("", "uid-old") {
		t.Fatal("Load retained stale uid-old after later record updated m1's MachineUID")
	}
	if b.PruneStandaloneUIDs(nil) {
		t.Fatal("PruneStandaloneUIDs unexpectedly pruned uid-new owned by m1")
	}
	if !b.IsRevoked("m1", "") || !b.IsRevoked("", "uid-new") {
		t.Fatal("uid-new owned by m1 was lost after PruneStandaloneUIDs")
	}

	b.Add(RevocationRecord{MachineID: "", MachineUID: "uid-new"})
	if b.PruneStandaloneUIDs(nil) {
		t.Fatal("Add with empty MachineID corrupted owned uid-new into a prunable standalone UID")
	}
	if !b.IsRevoked("", "uid-new") {
		t.Fatal("owned uid-new lost after Add(empty ID) + PruneStandaloneUIDs")
	}
}

func TestRevokeBookInvariantsRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var b RevokeBook
		idGen := rapid.SampledFrom([]wireids.MachineID{"", "m1", "m2", "m3"})
		uidGen := rapid.SampledFrom([]devicewire.NodeUID{"", "u1", "u2", "u3"})

		checkInvariants := func() {
			b.mu.RLock()
			defer b.mu.RUnlock()
			for id, rec := range b.byID {
				if id == "" {
					t.Fatalf("empty MachineID stored in byID: %+v", rec)
				}
				if rec.MachineUID != "" {
					owner, ok := b.byUID[rec.MachineUID]
					if !ok || owner == "" {
						t.Fatalf("byID[%q] has MachineUID=%q, but byUID[%q]=%q (ok=%v)", id, rec.MachineUID, rec.MachineUID, owner, ok)
					}
					ownerRec, ownerOK := b.byID[owner]
					if !ownerOK || ownerRec.MachineUID != rec.MachineUID {
						t.Fatalf("byUID[%q] points to %q (ok=%v, uid=%q), want record owning %q", rec.MachineUID, owner, ownerOK, ownerRec.MachineUID, rec.MachineUID)
					}
				}
			}
			for uid, owner := range b.byUID {
				if uid == "" {
					t.Fatalf("empty MachineUID stored in byUID")
				}
				if owner == "" {
					for id, rec := range b.byID {
						if rec.MachineUID == uid {
							t.Fatalf("standalone byUID[%q]==\"\" contradicts byID[%q].MachineUID==%q", uid, id, rec.MachineUID)
						}
					}
				} else {
					ownerRec, ok := b.byID[owner]
					if !ok || ownerRec.MachineUID != uid {
						t.Fatalf("dangling byUID[%q]=%q (ok=%v, rec.MachineUID=%q)", uid, owner, ok, ownerRec.MachineUID)
					}
				}
			}
		}

		steps := rapid.IntRange(1, 30).Draw(t, "steps")
		for range steps {
			switch rapid.IntRange(0, 5).Draw(t, "op") {
			case 0: // Load
				n := rapid.IntRange(0, 6).Draw(t, "n")
				recs := make([]RevocationRecord, n)
				for i := range recs {
					recs[i] = RevocationRecord{MachineID: idGen.Draw(t, "id"), MachineUID: uidGen.Draw(t, "uid")}
				}
				_ = b.Load(recs, nil)
			case 1: // Add
				b.Add(RevocationRecord{MachineID: idGen.Draw(t, "id"), MachineUID: uidGen.Draw(t, "uid")})
			case 2: // AddUID (standalone)
				b.AddUID(uidGen.Draw(t, "uid"), "")
			case 3: // Remove
				b.Remove(idGen.Draw(t, "id"))
			case 4: // RemoveStandaloneUID
				b.RemoveStandaloneUID(uidGen.Draw(t, "uid"))
			case 5: // PruneStandaloneUIDs
				keep := map[devicewire.NodeUID]bool{}
				if rapid.Bool().Draw(t, "keep_u1") {
					keep["u1"] = true
				}
				if rapid.Bool().Draw(t, "keep_u2") {
					keep["u2"] = true
				}
				b.PruneStandaloneUIDs(keep)
			}
			checkInvariants()
		}
	})
}

func TestServeUnrevokePublishesRestoredUIDAndSameVersionSyncRetainsFailedOriginUID(t *testing.T) {
	p := newFakeRevokePort()
	p.isCenter = false
	p.primary = "hub-center"
	p.uids["m-local"] = "uid-shared"
	// m-origin is an unresolved empty-UID row (not in p.uids, stored MachineUID == "").
	p.persisted["m-local"] = RevocationRecord{MachineID: "m-local", MachineUID: "uid-shared", RevokedBy: viaCenter}
	p.persisted["m-origin"] = RevocationRecord{MachineID: "m-origin", MachineUID: "", RevokedBy: viaCenter}
	p.book.Add(p.persisted["m-local"])
	p.book.Add(p.persisted["m-origin"])

	// Establish sync version (epoch=1, rev=5) before direct ServeUnrevoke.
	SyncFromCenter(context.Background(), p, 1, 5, []devicewire.RevokedNodeEntry{
		{MachineID: "m-local", MachineUID: "uid-shared"},
		{MachineID: "m-origin"},
	}, nil, nil)

	// Simulate DB failure when unrevoking the unresolved origin row.
	p.unrevokeErrs["m-origin"] = errors.New("db unavailable")
	raw, _ := json.Marshal(meshUnrevokeCall{
		MachineID:  "m-local",
		OriginID:   "m-origin",
		MachineUID: "uid-shared",
		Actor:      "admin",
	})
	if _, err := ServeUnrevoke(context.Background(), p, "hub-center", raw); err != nil {
		t.Fatalf("ServeUnrevoke: %v", err)
	}
	if !p.book.IsRevoked("", "uid-shared") {
		t.Fatal("uid-shared must stay revoked in book when m-origin unrevoke fails")
	}
	// Finding 1 (P1): connected managers must receive the restored UID revocation in devices.config.
	if !slices.Contains(p.lastPushedUIDs, devicewire.NodeUID("uid-shared")) {
		t.Fatalf("last PushDevicesConfig omitted restored uid-shared: pushed=%v", p.lastPushedUIDs)
	}
	if p.configPushes < 2 || p.broadcasts < 2 {
		t.Fatalf("expected PushDevicesConfig and BroadcastChanged after restoring uid-shared: pushes=%d broadcasts=%d", p.configPushes, p.broadcasts)
	}

	// Finding 2 (P2): a same-version snapshot (1, 5) without uid-shared must NOT prune uid-shared
	// while the failed empty-UID m-origin row remains revoked.
	SyncFromCenter(context.Background(), p, 1, 5, nil, nil, nil)
	if !p.book.IsRevoked("m-origin", "") || !p.book.IsRevoked("", "uid-shared") {
		t.Fatalf("same-version SyncFromCenter dropped failed-origin revocation: origin=%v uid=%v",
			p.book.IsRevoked("m-origin", ""), p.book.IsRevoked("", "uid-shared"))
	}

	// Even a newer snapshot (1, 6) must keep uid-shared while PersistUnrevoke(m-origin) keeps failing.
	SyncFromCenter(context.Background(), p, 1, 6, nil, nil, nil)
	if !p.book.IsRevoked("m-origin", "") || !p.book.IsRevoked("", "uid-shared") {
		t.Fatalf("newer SyncFromCenter dropped uid-shared while m-origin still failed to unrevoke: origin=%v uid=%v",
			p.book.IsRevoked("m-origin", ""), p.book.IsRevoked("", "uid-shared"))
	}

	// Once DB recovers and a newer authoritative snapshot (1, 7) reconciles m-origin, both m-origin
	// and its standalone uid-shared must be pruned cleanly and published.
	delete(p.unrevokeErrs, "m-origin")
	SyncFromCenter(context.Background(), p, 1, 7, nil, nil, nil)
	if p.book.IsRevoked("m-origin", "") || p.book.IsRevoked("", "uid-shared") {
		t.Fatalf("newer authoritative SyncFromCenter failed to clear reconciled m-origin/uid-shared: origin=%v uid=%v",
			p.book.IsRevoked("m-origin", ""), p.book.IsRevoked("", "uid-shared"))
	}
	if slices.Contains(p.lastPushedUIDs, devicewire.NodeUID("uid-shared")) {
		t.Fatalf("last PushDevicesConfig still had cleared uid-shared: %v", p.lastPushedUIDs)
	}
}

func TestServeUnrevokeAndSyncPartialFailureRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		p := newFakeRevokePort()
		p.isCenter = false
		p.primary = "hub-center"
		p.uids["m-local"] = "u1"
		p.persisted["m-local"] = RevocationRecord{MachineID: "m-local", MachineUID: "u1", RevokedBy: viaCenter}
		p.persisted["m-origin"] = RevocationRecord{MachineID: "m-origin", MachineUID: "", RevokedBy: viaCenter}
		p.book.Add(p.persisted["m-local"])
		p.book.Add(p.persisted["m-origin"])

		rev := int64(1)
		SyncFromCenter(context.Background(), p, 1, rev, []devicewire.RevokedNodeEntry{
			{MachineID: "m-local", MachineUID: "u1"},
			{MachineID: "m-origin"},
		}, nil, nil)

		originFails := rapid.Bool().Draw(t, "originFails")
		if originFails {
			p.unrevokeErrs["m-origin"] = errors.New("db err")
		}
		raw, _ := json.Marshal(meshUnrevokeCall{
			MachineID:  "m-local",
			OriginID:   "m-origin",
			MachineUID: "u1",
			Actor:      "admin",
		})
		if _, err := ServeUnrevoke(context.Background(), p, "hub-center", raw); err != nil {
			t.Fatalf("ServeUnrevoke: %v", err)
		}

		// Invariant: last pushed UID snapshot matches book.IsRevoked("", "u1").
		if got, pushed := p.book.IsRevoked("", "u1"), slices.Contains(p.lastPushedUIDs, devicewire.NodeUID("u1")); got != pushed {
			t.Fatalf("pushed UIDs diverged from book after ServeUnrevoke: book=%v pushed=%v", got, p.lastPushedUIDs)
		}
		if originFails && !p.book.IsRevoked("", "u1") {
			t.Fatal("u1 dropped when m-origin unrevoke failed")
		}

		// Same-version and newer sync steps must keep u1 whenever m-origin remains revoked.
		for range rapid.IntRange(1, 5).Draw(t, "syncs") {
			if rapid.Bool().Draw(t, "advanceRev") {
				rev++
			}
			if rapid.Bool().Draw(t, "healDB") {
				delete(p.unrevokeErrs, "m-origin")
			} else {
				p.unrevokeErrs["m-origin"] = errors.New("db err")
			}
			SyncFromCenter(context.Background(), p, 1, rev, nil, nil, nil)
			if p.book.IsRevoked("m-origin", "") && !p.book.IsRevoked("", "u1") {
				t.Fatalf("u1 pruned while failed m-origin remained revoked (rev=%d)", rev)
			}
			if got, pushed := p.book.IsRevoked("", "u1"), slices.Contains(p.lastPushedUIDs, devicewire.NodeUID("u1")); got != pushed {
				t.Fatalf("pushed UIDs diverged from book after SyncFromCenter(rev=%d): book=%v pushed=%v", rev, got, p.lastPushedUIDs)
			}
		}
	})
}

func TestServeUnrevokeLaterAliasOmittingFailedOriginPreservesPinnedUID(t *testing.T) {
	t.Run("later_unrevoke_with_uid_omitting_origin_retries_and_preserves_uid", func(t *testing.T) {
		p := newFakeRevokePort()
		p.isCenter = false
		p.primary = "hub-center"
		p.uids["m-local"] = "uid-shared"
		p.uids["m-alias2"] = "uid-shared"
		p.persisted["m-local"] = RevocationRecord{MachineID: "m-local", MachineUID: "uid-shared", RevokedBy: viaCenter}
		p.persisted["m-alias2"] = RevocationRecord{MachineID: "m-alias2", MachineUID: "uid-shared", RevokedBy: viaCenter}
		// m-origin has empty stored MachineUID and empty ResolveUID.
		p.persisted["m-origin"] = RevocationRecord{MachineID: "m-origin", MachineUID: "", RevokedBy: viaCenter}
		p.book.Add(p.persisted["m-local"])
		p.book.Add(p.persisted["m-alias2"])
		p.book.Add(p.persisted["m-origin"])

		SyncFromCenter(context.Background(), p, 1, 5, []devicewire.RevokedNodeEntry{
			{MachineID: "m-local", MachineUID: "uid-shared"},
			{MachineID: "m-alias2", MachineUID: "uid-shared"},
			{MachineID: "m-origin"},
		}, nil, nil)

		// First ServeUnrevoke fails on m-origin -> pins m-origin to uid-shared.
		p.unrevokeErrs["m-origin"] = errors.New("db unavailable")
		raw1, _ := json.Marshal(meshUnrevokeCall{
			MachineID:  "m-local",
			OriginID:   "m-origin",
			MachineUID: "uid-shared",
			Actor:      "admin",
		})
		if _, err := ServeUnrevoke(context.Background(), p, "hub-center", raw1); err != nil {
			t.Fatalf("first ServeUnrevoke: %v", err)
		}
		if !p.book.IsRevoked("", "uid-shared") {
			t.Fatal("uid-shared dropped after first ServeUnrevoke")
		}

		// Second ServeUnrevoke for another alias omits OriginID while m-origin still fails.
		raw2, _ := json.Marshal(meshUnrevokeCall{
			MachineID:  "m-other",
			MachineUID: "uid-shared",
			Actor:      "admin",
		})
		if _, err := ServeUnrevoke(context.Background(), p, "hub-center", raw2); err != nil {
			t.Fatalf("second ServeUnrevoke: %v", err)
		}
		if !p.book.IsRevoked("m-origin", "") {
			t.Fatal("m-origin should still be revoked")
		}
		if !p.book.IsRevoked("", "uid-shared") {
			t.Fatal("second ServeUnrevoke omitting OriginID cleared standalone uid-shared while pinned m-origin remained revoked")
		}
		if !slices.Contains(p.lastPushedUIDs, devicewire.NodeUID("uid-shared")) {
			t.Fatalf("last PushDevicesConfig omitted uid-shared while pinned m-origin remained revoked: %v", p.lastPushedUIDs)
		}

		// Same-version sync must also retain uid-shared.
		SyncFromCenter(context.Background(), p, 1, 5, nil, nil, nil)
		if !p.book.IsRevoked("", "uid-shared") {
			t.Fatal("same-version SyncFromCenter dropped uid-shared after second ServeUnrevoke")
		}

		// Once DB heals, a later ServeUnrevoke carrying uid-shared retries pinned m-origin and clears both.
		delete(p.unrevokeErrs, "m-origin")
		if _, err := ServeUnrevoke(context.Background(), p, "hub-center", raw2); err != nil {
			t.Fatalf("third ServeUnrevoke after heal: %v", err)
		}
		if p.book.IsRevoked("m-origin", "") || p.book.IsRevoked("", "uid-shared") {
			t.Fatalf("expected pinned m-origin and uid-shared to clear after heal: origin=%v uid=%v",
				p.book.IsRevoked("m-origin", ""), p.book.IsRevoked("", "uid-shared"))
		}
		if slices.Contains(p.lastPushedUIDs, devicewire.NodeUID("uid-shared")) {
			t.Fatalf("last PushDevicesConfig still had cleared uid-shared: %v", p.lastPushedUIDs)
		}
	})

	t.Run("later_unrevoke_with_empty_uid_and_direct_origin_cleanup", func(t *testing.T) {
		p := newFakeRevokePort()
		p.isCenter = false
		p.primary = "hub-center"
		p.uids["m-local"] = "uid-shared"
		p.persisted["m-local"] = RevocationRecord{MachineID: "m-local", MachineUID: "uid-shared", RevokedBy: viaCenter}
		p.persisted["m-origin"] = RevocationRecord{MachineID: "m-origin", MachineUID: "", RevokedBy: viaCenter}
		p.book.Add(p.persisted["m-local"])
		p.book.Add(p.persisted["m-origin"])

		p.unrevokeErrs["m-origin"] = errors.New("db unavailable")
		raw1, _ := json.Marshal(meshUnrevokeCall{
			MachineID:  "m-local",
			OriginID:   "m-origin",
			MachineUID: "uid-shared",
			Actor:      "admin",
		})
		if _, err := ServeUnrevoke(context.Background(), p, "hub-center", raw1); err != nil {
			t.Fatalf("first ServeUnrevoke: %v", err)
		}

		// Another alias carrying uid-shared is revoked and then unrevoked with empty c.MachineUID.
		p.persisted["m-alias2"] = RevocationRecord{MachineID: "m-alias2", MachineUID: "uid-shared", RevokedBy: viaCenter}
		p.book.Add(p.persisted["m-alias2"])
		raw2, _ := json.Marshal(meshUnrevokeCall{
			MachineID: "m-alias2",
			Actor:     "admin",
		})
		if _, err := ServeUnrevoke(context.Background(), p, "hub-center", raw2); err != nil {
			t.Fatalf("empty-uid ServeUnrevoke: %v", err)
		}
		if !p.book.IsRevoked("", "uid-shared") {
			t.Fatal("empty-uid ServeUnrevoke dropped uid-shared while pinned m-origin remained revoked")
		}
		if !slices.Contains(p.lastPushedUIDs, devicewire.NodeUID("uid-shared")) {
			t.Fatalf("last PushDevicesConfig omitted uid-shared after empty-uid ServeUnrevoke: %v", p.lastPushedUIDs)
		}

		// Once DB heals, unrevoking m-origin directly (even with empty c.MachineUID) clears its pinned standalone UID.
		delete(p.unrevokeErrs, "m-origin")
		raw3, _ := json.Marshal(meshUnrevokeCall{
			MachineID: "m-origin",
			Actor:     "admin",
		})
		if _, err := ServeUnrevoke(context.Background(), p, "hub-center", raw3); err != nil {
			t.Fatalf("origin ServeUnrevoke: %v", err)
		}
		if p.book.IsRevoked("m-origin", "") || p.book.IsRevoked("", "uid-shared") {
			t.Fatalf("expected m-origin and standalone uid-shared to clear: origin=%v uid=%v",
				p.book.IsRevoked("m-origin", ""), p.book.IsRevoked("", "uid-shared"))
		}
		if slices.Contains(p.lastPushedUIDs, devicewire.NodeUID("uid-shared")) {
			t.Fatalf("last PushDevicesConfig still had cleared uid-shared: %v", p.lastPushedUIDs)
		}
	})
}

func TestServeUnrevokePinnedAliasSequenceRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		p := newFakeRevokePort()
		p.isCenter = false
		p.primary = "hub-center"
		p.uids["m-local"] = "u1"
		p.persisted["m-local"] = RevocationRecord{MachineID: "m-local", MachineUID: "u1", RevokedBy: viaCenter}
		p.persisted["m-origin"] = RevocationRecord{MachineID: "m-origin", MachineUID: "", RevokedBy: viaCenter}
		p.book.Add(p.persisted["m-local"])
		p.book.Add(p.persisted["m-origin"])

		rev := int64(1)
		SyncFromCenter(context.Background(), p, 1, rev, []devicewire.RevokedNodeEntry{
			{MachineID: "m-local", MachineUID: "u1"},
			{MachineID: "m-origin"},
		}, nil, nil)

		// Pin m-origin to u1 via a failed origin unrevoke.
		p.unrevokeErrs["m-origin"] = errors.New("db err")
		rawPin, _ := json.Marshal(meshUnrevokeCall{
			MachineID:  "m-local",
			OriginID:   "m-origin",
			MachineUID: "u1",
			Actor:      "admin",
		})
		if _, err := ServeUnrevoke(context.Background(), p, "hub-center", rawPin); err != nil {
			t.Fatalf("pinning ServeUnrevoke: %v", err)
		}

		steps := rapid.IntRange(1, 10).Draw(t, "steps")
		for range steps {
			if rapid.Bool().Draw(t, "originFails") {
				p.unrevokeErrs["m-origin"] = errors.New("db err")
			} else {
				delete(p.unrevokeErrs, "m-origin")
			}
			switch rapid.IntRange(0, 3).Draw(t, "op") {
			case 0: // ServeUnrevoke another alias omitting OriginID, with or without MachineUID
				uid := devicewire.NodeUID("")
				if rapid.Bool().Draw(t, "includeUID") {
					uid = "u1"
				}
				if rapid.Bool().Draw(t, "seedAlias") {
					p.persisted["m-alias2"] = RevocationRecord{MachineID: "m-alias2", MachineUID: "u1", RevokedBy: viaCenter}
					p.book.Add(p.persisted["m-alias2"])
				}
				raw, _ := json.Marshal(meshUnrevokeCall{
					MachineID:  "m-alias2",
					MachineUID: uid,
					Actor:      "admin",
				})
				_, _ = ServeUnrevoke(context.Background(), p, "hub-center", raw)
			case 1: // ServeUnrevoke m-origin directly with empty MachineUID
				raw, _ := json.Marshal(meshUnrevokeCall{
					MachineID: "m-origin",
					Actor:     "admin",
				})
				_, _ = ServeUnrevoke(context.Background(), p, "hub-center", raw)
			case 2: // Direct local UnrevokeMachine on m-alias2
				p.persisted["m-alias2"] = RevocationRecord{MachineID: "m-alias2", MachineUID: "u1", RevokedBy: viaCenter}
				p.book.Add(p.persisted["m-alias2"])
				_, _ = UnrevokeMachine(context.Background(), p, "m-alias2", "admin", "http")
			case 3: // SyncFromCenter (same or newer rev)
				if rapid.Bool().Draw(t, "advanceRev") {
					rev++
				}
				SyncFromCenter(context.Background(), p, 1, rev, nil, nil, nil)
			}
			if p.book.IsRevoked("m-origin", "") && !p.book.IsRevoked("", "u1") {
				t.Fatalf("u1 dropped while pinned m-origin remained revoked")
			}
			if got, pushed := p.book.IsRevoked("", "u1"), slices.Contains(p.lastPushedUIDs, devicewire.NodeUID("u1")); got != pushed {
				t.Fatalf("pushed UIDs diverged from book: book=%v pushed=%v", got, p.lastPushedUIDs)
			}
		}
	})
}

func TestSyncFromCenterDoesNotCascadeUnrevokeProtectedAliases(t *testing.T) {
	t.Run("preserves_local_admin_revocation_sharing_uid", func(t *testing.T) {
		p := newFakeRevokePort()
		p.isCenter = false
		p.primary = "hub-center"
		p.uids["m-local"] = "uid-shared"

		// Member admin revokes m-local locally first (before m-center exists on this member).
		if _, err := RevokeMachine(t.Context(), p, "m-local", "uid-shared", "local-compromise", "admin", "admin"); err != nil {
			t.Fatalf("local RevokeMachine: %v", err)
		}
		// Center syncs m-center sharing the same physical UID, then later removes m-center from its snapshot.
		p.uids["m-center"] = "uid-shared"
		SyncFromCenter(t.Context(), p, 1, 2, []devicewire.RevokedNodeEntry{
			{MachineID: "m-center", MachineUID: "uid-shared"},
		}, nil, nil)
		if rec, ok := p.Book().Lookup("m-local"); !ok || rec.RevokedBy != "admin" {
			t.Fatalf("center sync hijacked local revocation ownership: ok=%v rec=%+v", ok, rec)
		}

		SyncFromCenter(t.Context(), p, 1, 3, nil, nil, nil)
		if p.Book().IsRevoked("m-center", "") {
			t.Fatal("expected center-owned m-center to be unrevoked by newer empty snapshot")
		}
		if !p.Book().IsRevoked("m-local", "") || !p.Book().IsRevoked("", "uid-shared") {
			t.Fatalf("SyncFromCenter wiped local admin revocation or shared UID: local=%v uid=%v",
				p.Book().IsRevoked("m-local", ""), p.Book().IsRevoked("", "uid-shared"))
		}
		if _, persisted := p.persisted["m-local"]; !persisted {
			t.Fatal("SyncFromCenter deleted persisted local admin revocation m-local")
		}
		if !slices.Contains(p.lastPushedUIDs, devicewire.NodeUID("uid-shared")) {
			t.Fatalf("last PushDevicesConfig omitted locally revoked uid-shared: %v", p.lastPushedUIDs)
		}
	})

	t.Run("preserves_local_admin_revocation_when_unrevoking_center_alias", func(t *testing.T) {
		p := newFakeRevokePort()
		p.isCenter = false
		p.primary = "hub-center"
		p.uids["m-local"] = "uid-shared"
		p.uids["m-center"] = "uid-shared"
		p.persisted["m-local"] = RevocationRecord{MachineID: "m-local", MachineUID: "uid-shared", Reason: "local", RevokedBy: "admin"}
		p.persisted["m-center"] = RevocationRecord{MachineID: "m-center", MachineUID: "uid-shared", Reason: "synced from center", RevokedBy: viaCenter}
		p.book.Add(p.persisted["m-local"])
		p.book.Add(p.persisted["m-center"])

		SyncFromCenter(t.Context(), p, 1, 3, nil, nil, nil)
		if p.Book().IsRevoked("m-center", "") {
			t.Fatal("expected center-owned m-center to be unrevoked")
		}
		if !p.Book().IsRevoked("m-local", "") || !p.Book().IsRevoked("", "uid-shared") {
			t.Fatalf("SyncFromCenter cascaded unrevoke onto local admin revocation: local=%v uid=%v",
				p.Book().IsRevoked("m-local", ""), p.Book().IsRevoked("", "uid-shared"))
		}
		if _, persisted := p.persisted["m-local"]; !persisted {
			t.Fatal("SyncFromCenter deleted persisted local admin revocation m-local")
		}
		if !slices.Contains(p.lastPushedUIDs, devicewire.NodeUID("uid-shared")) {
			t.Fatalf("last PushDevicesConfig omitted locally revoked uid-shared: %v", p.lastPushedUIDs)
		}
	})

	t.Run("preserves_floor_protected_alias_on_same_version_sync", func(t *testing.T) {
		p := newFakeRevokePort()
		p.isCenter = false
		p.primary = "hub-center"
		p.uids["m-old"] = "uid-shared"
		p.uids["m-fresh"] = "uid-shared"

		// m-old was synced at rev=1 without a directUnrevokeFloor; rev=2 baseline arrives.
		SyncFromCenter(t.Context(), p, 1, 1, []devicewire.RevokedNodeEntry{
			{MachineID: "m-old", MachineUID: "uid-shared"},
		}, nil, nil)
		SyncFromCenter(t.Context(), p, 1, 2, []devicewire.RevokedNodeEntry{
			{MachineID: "m-old", MachineUID: "uid-shared"},
		}, nil, nil)

		// Direct ServeRevoke for m-fresh at rev=2 sets directUnrevokeFloor=(1,2) on m-fresh.
		// Simulate m-old having lost its floor (e.g. m-old was not matched by m-fresh's UID at ServeRevoke time,
		// or m-old was synced earlier and cleared its floor on rev=2 before m-fresh arrived without UID resolution).
		p.uids["m-old"] = ""
		if _, err := ServeRevoke(t.Context(), p, "hub-center", json.RawMessage(`{"machine_id":"m-fresh","machine_uid":"uid-shared","reason":"urgent"}`)); err != nil {
			t.Fatalf("ServeRevoke: %v", err)
		}
		// Ensure m-old has no floor while m-fresh does, and both carry uid-shared.
		p.book.syncMu.Lock()
		delete(p.book.directUnrevokeFloor, "m-old")
		p.book.syncMu.Unlock()

		// Replay of same-version snapshot (1,2) omitting both must NOT cascade-unrevoke floor-protected m-fresh.
		SyncFromCenter(t.Context(), p, 1, 2, nil, nil, nil)
		if !p.Book().IsRevoked("m-fresh", "") || !p.Book().IsRevoked("", "uid-shared") {
			t.Fatalf("same-version SyncFromCenter cascade-unrevoked floor-protected m-fresh: fresh=%v uid=%v",
				p.Book().IsRevoked("m-fresh", ""), p.Book().IsRevoked("", "uid-shared"))
		}
	})

	t.Run("preserves_wanted_alias_when_legacy_empty_uid_alias_omitted", func(t *testing.T) {
		p := newFakeRevokePort()
		p.isCenter = false
		p.primary = "hub-center"
		// Legacy center row m-legacy has empty stored MachineUID, while ResolveUID resolves it to uid-shared
		// and a transient DB error prevented backfilling m-legacy's UID during the same sync pass.
		p.persisted["m-legacy"] = RevocationRecord{MachineID: "m-legacy", MachineUID: "", RevokedBy: viaCenter}
		p.persisted["m-active"] = RevocationRecord{MachineID: "m-active", MachineUID: "uid-shared", RevokedBy: viaCenter}
		p.book.Add(p.persisted["m-legacy"])
		p.book.Add(p.persisted["m-active"])
		p.uids["m-legacy"] = "uid-shared"
		p.revokeErrs["m-legacy"] = errors.New("transient db write error")

		// Authoritative snapshot keeps m-active / uid-shared, omitting m-legacy.
		SyncFromCenter(t.Context(), p, 1, 4, []devicewire.RevokedNodeEntry{
			{MachineID: "m-active", MachineUID: "uid-shared"},
		}, nil, nil)
		if !p.Book().IsRevoked("m-active", "") || !p.Book().IsRevoked("", "uid-shared") {
			t.Fatalf("SyncFromCenter wiped wanted m-active via legacy alias cascade: active=%v uid=%v",
				p.Book().IsRevoked("m-active", ""), p.Book().IsRevoked("", "uid-shared"))
		}
		if _, persisted := p.persisted["m-active"]; !persisted {
			t.Fatal("SyncFromCenter deleted persisted wanted revocation m-active")
		}
	})
}

func TestSyncFromCenterAliasIsolationRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		p := newFakeRevokePort()
		p.isCenter = false
		p.primary = "hub-center"
		const sharedUID = devicewire.NodeUID("uid-shared")

		hasLocal := rapid.Bool().Draw(t, "hasLocal")
		localEmptyUID := rapid.Bool().Draw(t, "localEmptyUID")
		p.uids["m-local"] = sharedUID
		p.uids["m-center"] = sharedUID
		p.uids["m-legacy"] = sharedUID
		if hasLocal {
			storedUID := sharedUID
			if localEmptyUID {
				storedUID = ""
			}
			p.persisted["m-local"] = RevocationRecord{MachineID: "m-local", MachineUID: storedUID, Reason: "local", RevokedBy: "admin"}
			p.book.Add(p.persisted["m-local"])
			if storedUID == "" {
				p.book.AddUID(sharedUID, "")
			}
		}
		if rapid.Bool().Draw(t, "seedLegacy") {
			p.persisted["m-legacy"] = RevocationRecord{MachineID: "m-legacy", MachineUID: "", RevokedBy: viaCenter}
			p.book.Add(p.persisted["m-legacy"])
		}

		rev := int64(1)
		syncedRev := int64(0)
		steps := rapid.IntRange(1, 12).Draw(t, "steps")
		for range steps {
			if rapid.Bool().Draw(t, "legacyRevokeErr") {
				p.revokeErrs["m-legacy"] = errors.New("transient db err")
			} else {
				delete(p.revokeErrs, "m-legacy")
			}
			floorRev := int64(-1)
			if rapid.Bool().Draw(t, "directServeRevoke") {
				if _, err := ServeRevoke(context.Background(), p, "hub-center", json.RawMessage(`{"machine_id":"m-fresh","machine_uid":"uid-shared","reason":"urgent"}`)); err != nil {
					t.Fatalf("ServeRevoke: %v", err)
				}
				floorRev = syncedRev
			}
			advanced := rapid.Bool().Draw(t, "advanceRev")
			if advanced {
				rev++
			}
			wantCenter := rapid.Bool().Draw(t, "wantCenter")
			var entries []devicewire.RevokedNodeEntry
			if wantCenter {
				entries = append(entries, devicewire.RevokedNodeEntry{MachineID: "m-center", MachineUID: sharedUID})
			}
			SyncFromCenter(context.Background(), p, 1, rev, entries, nil, nil)
			if rev > syncedRev {
				syncedRev = rev
			}

			if hasLocal {
				rec, ok := p.Book().Lookup("m-local")
				if !ok {
					t.Fatalf("local admin revocation m-local was removed by SyncFromCenter(rev=%d, wantCenter=%v)", rev, wantCenter)
				}
				if rec.RevokedBy != "admin" {
					t.Fatalf("local admin revocation ownership overwritten to %q", rec.RevokedBy)
				}
				if !p.Book().IsRevoked("", sharedUID) {
					t.Fatalf("shared UID dropped while local admin revocation m-local remained active")
				}
			}
			if floorRev == rev {
				if !p.Book().IsRevoked("m-fresh", "") || !p.Book().IsRevoked("", sharedUID) {
					t.Fatalf("same-version SyncFromCenter(rev=%d) unrevoked floor-protected m-fresh", rev)
				}
			}
			if wantCenter {
				if !p.Book().IsRevoked("m-center", "") || !p.Book().IsRevoked("", sharedUID) {
					t.Fatalf("wanted m-center or shared UID missing after SyncFromCenter(rev=%d)", rev)
				}
			}
			if p.configPushes > 0 {
				if got, pushed := p.Book().IsRevoked("", sharedUID), slices.Contains(p.lastPushedUIDs, sharedUID); got != pushed {
					t.Fatalf("last PushDevicesConfig UID state (%v) diverged from book (%v)", pushed, got)
				}
			}
		}
	})
}

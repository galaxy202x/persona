package db

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
)

func ownerScope(id string) extension.StorageScope {
	return extension.StorageScope{PublicID: id, Owner: true}
}

func readOwnerRecords(t *testing.T, d *DB, id, space string) map[string]string {
	t.Helper()
	view, err := d.OpenOwnerRecords(t.Context(), ownerScope(id), space)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = view.Close() }()
	collections, err := view.RecordCollections(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, collection := range collections {
		for after := extension.RecordSequence(0); ; {
			rows, err := view.RecordsAfter(t.Context(), collection, after, 2)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range rows {
				out[string(collection)+"/"+string(row.Key)] = string(row.Data)
				after = row.Seq
			}
			if len(rows) < 2 {
				break
			}
		}
	}
	return out
}

func onlySpace(t *testing.T, d *DB, id string) OwnerRecordSpace {
	t.Helper()
	spaces, err := d.OwnerRecordSpaces(t.Context(), ownerScope(id))
	if err != nil || len(spaces) != 1 {
		t.Fatalf("spaces = %+v, %v; want one", spaces, err)
	}
	return spaces[0]
}

// The owner reads what an extension stored while it is on, switched off and uninstalled; only an explicit purge ends it.
func TestOwnerReadsRecordsThroughDisableAndUninstall(t *testing.T) {
	d := open(t)
	const id = "fixture-records-owner"
	fixture := newRecordFixtureSpace(t, d, id)
	other := newRecordFixtureSpace(t, d, "fixture-records-owner-other")
	mustCommitRecords(t, d, other, nil, recordPut("entries", "theirs", 0, []byte{1}, []byte(`"other"`)))
	want := map[string]string{}
	for i := range 5 {
		key, value := fmt.Sprintf("key-%d", i), fmt.Sprintf(`{"n":%d}`, i)
		mustCommitRecords(t, d, fixture, nil, recordPut("entries", key, 0, []byte{byte(9 - i)}, []byte(value)))
		want["entries/"+key] = value
	}
	mustCommitRecords(t, d, fixture, nil, recordPut("state", "one", 0, []byte{1}, []byte(`true`)))
	want["state/one"] = `true`

	check := func(when string, retained bool) OwnerRecordSpace {
		t.Helper()
		space := onlySpace(t, d, id)
		if space.ID != fixture.spaceID || space.Retained != retained || space.Generation.IsZero() || space.RetiredAt.IsZero() == retained {
			t.Fatalf("%s: space = %+v", when, space)
		}
		if len(space.Collections) != 2 || space.Collections[0].Name != "entries" || space.Collections[0].Records != 5 ||
			space.Collections[1].Name != "state" || space.Collections[1].Records != 1 {
			t.Fatalf("%s: collections = %+v", when, space.Collections)
		}
		got := readOwnerRecords(t, d, id, space.ID)
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("%s: records = %v, want %v", when, got, want)
		}
		return space
	}
	check("enabled", false)

	fixture.row.Enabled, fixture.row.NewInstallation = false, false
	if err := d.PutExtension(t.Context(), fixture.row); err != nil {
		t.Fatal(err)
	}
	check("disabled", false)

	if err := d.DeleteExtensionRecordRetainingData(t.Context(), fixture.row, true); err != nil {
		t.Fatal(err)
	}
	retired := check("uninstalled", true)

	if purged, err := d.PurgeRetainedSpace(t.Context(), extension.StorageScope{PublicID: id, Owner: true, InstalledAt: retired.Generation},
		retired.ID, func(string) error { return nil }); err != nil || !purged {
		t.Fatalf("purge = %v, %v", purged, err)
	}
	if spaces, err := d.OwnerRecordSpaces(t.Context(), ownerScope(id)); err != nil || len(spaces) != 0 {
		t.Fatalf("after a purge: %+v, %v", spaces, err)
	}
}

func TestOwnerRecordsRefuseOthersAndForeignSpaces(t *testing.T) {
	d := open(t)
	fixture := newRecordFixtureSpace(t, d, "fixture-records-owner-scope")
	other := newRecordFixtureSpace(t, d, "fixture-records-owner-foreign")
	mustCommitRecords(t, d, other, nil, recordPut("entries", "theirs", 0, []byte{1}, []byte("1")))
	notOwner := extension.StorageScope{PublicID: "fixture-records-owner-scope"}
	if _, err := d.OwnerRecordSpaces(t.Context(), notOwner); !errors.Is(err, extension.ErrStorageDenied) {
		t.Fatalf("listing without the owner = %v", err)
	}
	if _, err := d.OpenOwnerRecords(t.Context(), notOwner, fixture.spaceID); !errors.Is(err, extension.ErrStorageDenied) {
		t.Fatalf("opening without the owner = %v", err)
	}
	for _, space := range []string{other.spaceID, "missing", ""} {
		view, err := d.OpenOwnerRecords(t.Context(), ownerScope("fixture-records-owner-scope"), space)
		if err == nil {
			_ = view.Close() // an open snapshot would keep the database from closing
		}
		if !errors.Is(err, extension.ErrStorageScope) {
			t.Fatalf("space %q = %v, want ErrStorageScope", space, err)
		}
	}
}

// A record that changes while an export runs gets a new sequence. The export's snapshot still holds it as it was.
func TestOwnerRecordsKeepOneSnapshot(t *testing.T) {
	d := open(t)
	const id = "fixture-records-owner-snapshot"
	fixture := newRecordFixtureSpace(t, d, id)
	first := mustCommitRecords(t, d, fixture, nil,
		recordPut("entries", "a", 0, []byte{1}, []byte("1")), recordPut("entries", "b", 0, []byte{1}, []byte("1")))
	view, err := d.OpenOwnerRecords(t.Context(), ownerScope(id), fixture.spaceID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = view.Close() }()
	page, err := view.RecordsAfter(t.Context(), "entries", 0, 1)
	if err != nil || len(page) != 1 || page[0].Key != "a" {
		t.Fatalf("first page = %+v, %v", page, err)
	}
	mustCommitRecords(t, d, fixture, nil, recordPut("entries", "b", int64(first.Heads[0].HighSeq), []byte{1}, []byte("2")))
	rest, err := view.RecordsAfter(t.Context(), "entries", page[0].Seq, 10)
	if err != nil || len(rest) != 1 || rest[0].Key != "b" || string(rest[0].Data) != "1" {
		t.Fatalf("rest = %+v, %v; want b as it was", rest, err)
	}
	if _, err := view.tx.Exec(context.Background(), `DELETE FROM extension_records`); err == nil {
		t.Fatal("the owner's view can write")
	}
}

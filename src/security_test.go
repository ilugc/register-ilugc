package register

import (
	"bytes"
	"encoding/csv"
	"path/filepath"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func newTestDb(t *testing.T) *Db {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "test.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&MParticipant{}); err != nil {
		t.Fatal(err)
	}
	return &Db{Db: db}
}

func TestParticipantCapabilityFlow(t *testing.T) {
	db := newTestDb(t)
	first := &Participant{
		RegisteredTimeMicro: time.Now().UnixMicro(),
		Name:                "Alice Test",
		Email:               "alice@example.com",
		Mobile:              "9876543210",
		Org:                 "ACME",
		Place:               "Chennai",
	}
	token, err := db.ParticipantWrite(first)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if len(token) != 32 {
		t.Fatalf("token length = %d, want 32", len(token))
	}
	if _, err := db.ParticipantRead(token, 0); err != nil {
		t.Fatalf("read by token: %v", err)
	}

	base, err := db.ParticipantChksum(first)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ParticipantRead(base, 0); err == nil {
		t.Fatal("base checksum resolved as a token")
	}

	second := &Participant{
		RegisteredTimeMicro: time.Now().UnixMicro(),
		Name:                "Alice Test",
		Email:               "alice@example.com",
		Mobile:              "9876543210",
		Org:                 "Updated",
		Place:               "Updated",
	}
	token2, err := db.ParticipantWrite(second)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if len(token2) != 32 || token2 == token {
		t.Fatalf("update token = %q, want a fresh 32-char token", token2)
	}
	if _, err := db.ParticipantRead(token, 0); err == nil {
		t.Fatal("old token still resolves after rotation")
	}
	got, err := db.ParticipantRead(token2, 0)
	if err != nil {
		t.Fatalf("read after update: %v", err)
	}
	if got.Org != "Updated" || got.Place != "Updated" {
		t.Fatalf("row was not updated: %+v", got)
	}

	if _, err := db.ParticipantRead("deadbeef", 0); err == nil {
		t.Fatal("wrong token resolved")
	}
	if err := db.ParticipantDelete(""); err == nil {
		t.Fatal("empty token deleted")
	}
	if err := db.ParticipantDelete("deadbeef"); err == nil {
		t.Fatal("wrong token deleted")
	}
	if err := db.ParticipantDelete(token2); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := db.ParticipantRead(token2, 0); err == nil {
		t.Fatal("deleted record still readable")
	}
}

func TestParticipantCsvDoesNotExposeSecret(t *testing.T) {
	db := newTestDb(t)
	token, err := db.ParticipantWrite(&Participant{
		RegisteredTimeMicro: time.Now().UnixMicro(),
		Name:                "Alice Test",
		Email:               "alice@example.com",
		Mobile:              "9876543210",
		Org:                 "ACME",
		Place:               "Chennai",
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := db.ParticipantCsv(0, []string{"RegisteredTimeMicro"})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(token)) {
		t.Fatal("CSV contains secret token")
	}
	rows, err := csv.NewReader(bytes.NewReader(data)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	for _, header := range rows[0] {
		if header == "Secret" {
			t.Fatal("CSV contains Secret header")
		}
	}
}

func TestParticipantWriteHandlesLegacyEmptySecret(t *testing.T) {
	db := newTestDb(t)
	old := &Participant{
		RegisteredTimeMicro: 100,
		Name:                "Alice Test",
		Email:               "alice@example.com",
		Mobile:              "9876543210",
		Org:                 "Old",
		Place:               "Old",
	}
	base, err := db.ParticipantChksum(old)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Create(&MParticipant{Chksum: base, Participant: *old}).Error; err != nil {
		t.Fatal(err)
	}

	next := &Participant{
		RegisteredTimeMicro: 200,
		Name:                "Alice Test",
		Email:               "alice@example.com",
		Mobile:              "9876543210",
		Org:                 "",
		Place:               "",
	}
	token, err := db.ParticipantWrite(next)
	if err != nil {
		t.Fatalf("legacy re-register: %v", err)
	}
	if token == "" {
		t.Fatal("legacy row did not get a token")
	}
	got, err := db.ParticipantRead(token, 0)
	if err != nil {
		t.Fatalf("read legacy token: %v", err)
	}
	if got.Org != "" || got.Place != "" {
		t.Fatalf("legacy fields survived: org=%q place=%q", got.Org, got.Place)
	}
}

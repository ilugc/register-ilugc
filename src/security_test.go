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

func TestParticipantWriteSecretCapability(t *testing.T) {
	db := newTestDb(t)
	first := &Participant{
		RegisteredTimeMicro: time.Now().UnixMicro(),
		Name:                "Alice Test",
		Email:               "alice@example.com",
		Mobile:              "9876543210",
		Org:                 "ACME",
		Place:               "Chennai",
	}
	chksum, secret, created, err := db.ParticipantWrite(first, 0)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if !created {
		t.Fatal("expected create")
	}
	if len(secret) != 32 {
		t.Fatalf("secret length = %d, want 32", len(secret))
	}

	second := &Participant{
		Name:   "Alice Test",
		Email:  "alice@example.com",
		Mobile: "9876543210",
		Org:    "Updated",
		Place:  "Updated",
	}
	chksum2, secret2, created2, err := db.ParticipantWrite(second, 0)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if created2 {
		t.Fatal("expected update")
	}
	if secret2 != "" {
		t.Fatalf("update returned secret %q", secret2)
	}
	if chksum2 != chksum {
		t.Fatalf("chksum changed: %s -> %s", chksum, chksum2)
	}

	stored, err := db.ParticipantRead(chksum, 0)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if stored.Secret != secret {
		t.Fatalf("stored secret %q != %q", stored.Secret, secret)
	}
}

func TestParticipantCsvDoesNotExposeSecret(t *testing.T) {
	db := newTestDb(t)
	_, secret, _, err := db.ParticipantWrite(&Participant{
		RegisteredTimeMicro: time.Now().UnixMicro(),
		Name:                "Alice Test",
		Email:               "alice@example.com",
		Mobile:              "9876543210",
		Org:                 "ACME",
		Place:               "Chennai",
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	data, err := db.ParticipantCsv(0, []string{"RegisteredTimeMicro"})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(secret)) {
		t.Fatal("CSV contains secret capability")
	}
	rows, err := csv.NewReader(bytes.NewReader(data)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) < 2 {
		t.Fatalf("CSV rows = %d, want at least 2", len(rows))
	}
	for _, header := range rows[0] {
		if header == "Secret" {
			t.Fatal("CSV contains Secret header")
		}
	}
}

func TestCheckSecretRejectsEmptyAndWrongSecrets(t *testing.T) {
	reg := &Register{}
	cases := []struct {
		name      string
		stored    string
		presented string
		wantErr   bool
	}{
		{"empty stored", "", "", true},
		{"empty presented", "deadbeef", "", true},
		{"wrong", "deadbeef", "cafebabe", true},
		{"match", "deadbeef", "deadbeef", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := reg.CheckSecret(&Participant{Secret: tc.stored}, tc.presented)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestParticipantDeleteRequiresSecret(t *testing.T) {
	db := newTestDb(t)
	chksum, secret, _, err := db.ParticipantWrite(&Participant{
		Name:   "Alice Test",
		Email:  "alice@example.com",
		Mobile: "9876543210",
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ParticipantDelete(chksum, "wrong"); err == nil {
		t.Fatal("delete with wrong secret succeeded")
	}
	if err := db.ParticipantDelete(chksum, ""); err == nil {
		t.Fatal("delete with empty secret succeeded")
	}
	if _, err := db.ParticipantRead(chksum, 0); err != nil {
		t.Fatalf("record deleted too early: %v", err)
	}
	if err := db.ParticipantDelete(chksum, secret); err != nil {
		t.Fatalf("delete with correct secret: %v", err)
	}
	if _, err := db.ParticipantRead(chksum, 0); err == nil {
		t.Fatal("record still readable after delete")
	}
}

func TestParticipantWriteScopesToCurrentEventAndPreservesHistory(t *testing.T) {
	db := newTestDb(t)

	oldParticipant := &Participant{
		RegisteredTimeMicro: 100,
		Name:                "Alice Test",
		Email:               "alice@example.com",
		Mobile:              "9876543210",
		Org:                 "Old",
		Place:               "Old",
	}
	chksum, oldSecret, created, err := db.ParticipantWrite(oldParticipant, 0)
	if err != nil || !created {
		t.Fatalf("old create: created=%v err=%v", created, err)
	}

	newParticipant := &Participant{
		RegisteredTimeMicro: 200,
		Name:                "Alice Test",
		Email:               "alice@example.com",
		Mobile:              "9876543210",
		Org:                 "New",
		Place:               "New",
	}
	newChksum, newSecret, newCreated, err := db.ParticipantWrite(newParticipant, 150)
	if err != nil {
		t.Fatalf("new event write: %v", err)
	}
	if !newCreated {
		t.Fatal("expected new event registration to create a new row")
	}
	if newChksum != chksum {
		t.Fatalf("chksum changed: %s -> %s", chksum, newChksum)
	}
	if newSecret == "" || newSecret == oldSecret {
		t.Fatalf("expected fresh secret, got %q (old %q)", newSecret, oldSecret)
	}

	var rows []MParticipant
	if err := db.Db.Where("chksum = ?", chksum).Order("registered_time_micro asc").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("history rows = %d, want 2", len(rows))
	}
	if rows[0].Secret != oldSecret || rows[1].Secret != newSecret {
		t.Fatal("historical row was modified or new row missing")
	}

	read, err := db.ParticipantRead(chksum, 150)
	if err != nil {
		t.Fatalf("read current event: %v", err)
	}
	if read.Secret != newSecret {
		t.Fatalf("current read secret = %q, want %q", read.Secret, newSecret)
	}
}

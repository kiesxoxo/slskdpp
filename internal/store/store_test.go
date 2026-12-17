package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestOpenMigratesOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "slskdpp.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO downloads (username, filename, size, dest, state, created, updated,transfer_id) VALUES ('u', 'f', 1, 'd', 'queued', 0, 0,'test')`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	// Reopening keeps data and does not re-run migrations.
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n, version int
	db.QueryRow("SELECT count(*) FROM downloads").Scan(&n)
	db.QueryRow("PRAGMA user_version").Scan(&version)
	if n != 1 || version != 7 {
		t.Errorf("rows %d version %d", n, version)
	}
	var mode string
	db.QueryRow("PRAGMA journal_mode").Scan(&mode)
	if mode != "wal" {
		t.Errorf("journal mode %q", mode)
	}
}

func TestTransferIdentityUpgrade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, file := range []string{"001_downloads.sql", "006_slskd_compat.sql"} {
		body, err := migrations.ReadFile("migrations/" + file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec(string(body)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = db.Exec(`PRAGMA user_version=6;
 INSERT INTO downloads(id,username,filename,size,dest,state,created,updated,batch)
 VALUES(42,'alice','album/song',4,'album/song','queued',1,1,'b')`); err != nil {
		t.Fatal(err)
	}
	if err = migrate(db); err != nil {
		t.Fatal(err)
	}
	var id, user, file, batch string
	if err = db.QueryRow("SELECT transfer_id,original_user,original_file,batch FROM downloads WHERE id=42").Scan(&id, &user, &file, &batch); err != nil {
		t.Fatal(err)
	}
	if id != "00000000-0000-4000-8000-00000000002a" || user != "alice" || file != "album/song" || batch != "b" {
		t.Fatal(id, user, file, batch)
	}
}

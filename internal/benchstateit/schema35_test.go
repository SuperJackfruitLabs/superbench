package benchstateit

import (
	"strconv"
	"strings"
	"testing"

	. "forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
)

// Every state from 30 to 34 reaches 35 with an empty relay connection table
// that checks its end reason, and migrating again changes nothing.
func TestUpgrade35FromEachVersion(t *testing.T) {
	for _, version := range []int{30, 31, 32, 33, 34} {
		t.Run(strconv.Itoa(version), func(t *testing.T) {
			db := schema(t, version, registered("card"))
			if err := migrateForTest(db, t.TempDir(), nil); err != nil {
				t.Fatal(err)
			}
			assertVersion(t, db, 35)
			if err := CheckVersion(db); err != nil {
				t.Fatal(err)
			}
			var n int
			if err := db.QueryRow(`SELECT count(*) FROM remote_relay_connections`).Scan(&n); err != nil || n != 0 {
				t.Fatal("relay table", n, err)
			}
			if _, err := db.Exec(`INSERT INTO remote_relay_connections(relay,fingerprint,source,started_at) VALUES ('r','f','s','t')`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`INSERT INTO remote_relay_connections(relay,fingerprint,source,started_at,end_reason) VALUES ('r','f','s','t','bogus')`); err == nil || !strings.Contains(err.Error(), "CHECK") {
				t.Fatal("end reason unchecked", err)
			}
			if err := migrateForTest(db, t.TempDir(), nil); err != nil {
				t.Fatal("current state migrated again", err)
			}
			if err := db.QueryRow(`SELECT count(*) FROM remote_relay_connections`).Scan(&n); err != nil || n != 1 {
				t.Fatal("rows after second migration", n, err)
			}
		})
	}
}

// The documented downgrade (docs/pilot-installation.md, Rollback across schemas
// 35 and 34) starts with the SQL below: the state then reads at schema 34 with every
// bench change, and migrating again brings it back to 35.
func TestDowngradeFrom35(t *testing.T) {
	db := schema(t, 34, registered("card"))
	if err := migrateForTest(db, t.TempDir(), nil); err != nil {
		t.Fatal(err)
	}
	assertVersion(t, db, 35)
	if _, err := db.Exec(`INSERT INTO remote_relay_connections(relay,fingerprint,source,started_at) VALUES ('r','f','s','t')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DROP TABLE remote_relay_connections; PRAGMA user_version=34;"); err != nil {
		t.Fatal(err)
	}
	assertVersion(t, db, 34)
	rows, err := LoadKinds(db, t.TempDir())
	if err != nil || rows["card"] == nil {
		t.Fatal("bench lost by the downgrade", rows, err)
	}
	if err = migrateForTest(db, t.TempDir(), nil); err != nil {
		t.Fatal("migrating again", err)
	}
	assertVersion(t, db, 35)
	var n int
	if err = db.QueryRow(`SELECT count(*) FROM remote_relay_connections`).Scan(&n); err != nil || n != 0 {
		t.Fatal("relay table after roll forward", n, err)
	}
}

package pgstore_test

import (
	"errors"
	"testing"

	"github.com/ZacxDev/cairn/internal/pgstore"
)

// TestTheQueryDSNsCredentialsAreReadInBothSpellings — provisioning sets the query role's password from
// its DSN, so the user and password must come out of both libpq spellings exactly, quoting and escapes
// included; a DSN missing either is refused rather than provisioning a role with an empty password.
// Everything is SYNTHETIC.
func TestTheQueryDSNsCredentialsAreReadInBothSpellings(t *testing.T) {
	for dsn, want := range map[string][2]string{
		"postgres://cq_reader:s3cr%40t@db.invalid:5432/cairn?sslmode=disable":  {"cq_reader", "s3cr@t"},
		"postgresql://db.invalid/cairn?user=cq_reader&password=p%20w":          {"cq_reader", "p w"},
		"host=db.invalid user=cq_reader password=plain dbname=cairn":           {"cq_reader", "plain"},
		"host=db.invalid user = cq_reader password = 'two words' dbname=cairn": {"cq_reader", "two words"},
		`host=db.invalid user=cq_reader password='a \'quoted\' one' dbname=x`:  {"cq_reader", "a 'quoted' one"},
		`  user=cq_reader   password=back\\slash  `:                            {"cq_reader", `back\slash`},
	} {
		user, password, err := pgstore.LogQueryDSNCredentials(dsn)
		if err != nil || user != want[0] || password != want[1] {
			t.Errorf("%q: (%q, %q, %v), want %q", dsn, user, password, err, want)
		}
	}
	for _, dsn := range []string{"host=db.invalid user=cq_reader", "postgres://cq_reader@db.invalid/cairn", "password=x"} {
		if _, _, err := pgstore.LogQueryDSNCredentials(dsn); !errors.Is(err, pgstore.ErrLogQueryCredentials) {
			t.Errorf("%q: %v, want ErrLogQueryCredentials", dsn, err)
		}
	}
	if _, _, err := pgstore.LogQueryDSNCredentials("host=db.invalid password='unterminated"); err == nil {
		t.Error("an unterminated quote parsed")
	}
}

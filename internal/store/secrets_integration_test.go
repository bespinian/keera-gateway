package store

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestResealSecretsReplacesOnlyWhatItIsGiven(t *testing.T) {
	st, ctx := db(t)
	anOrg(t, st, ctx, "org_1")
	if _, err := st.Pool().Exec(ctx, `INSERT INTO identities (external_id, refresh_token)
		VALUES ('oidc:ada', 'old-ada'), ('oidc:bob', 'old-bob'), ('oidc:cy', NULL)`); err != nil {
		t.Fatal(err)
	}
	var seen []SealedValue
	n, err := st.ResealSecrets(ctx, func(v SealedValue) []byte {
		seen = append(seen, v)
		if v.ExternalID == "oidc:ada" {
			return []byte("new-ada")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("replaced %d, want 1", n)
	}
	var tokens []SealedValue
	for _, v := range seen {
		if v.Kind == SealedRefreshToken {
			tokens = append(tokens, v)
		}
	}
	if len(tokens) != 2 {
		t.Errorf("was shown %d refresh tokens, want the 2 stored", len(tokens))
	}
	for id, want := range map[string]string{"oidc:ada": "new-ada", "oidc:bob": "old-bob"} {
		var got []byte
		if err := st.Pool().QueryRow(ctx, "SELECT refresh_token FROM identities WHERE external_id = $1",
			id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, []byte(want)) {
			t.Errorf("%s: %q, want %q", id, got, want)
		}
	}
}

// A sealed column left out of sealedColumns is not moved to a new key, and
// stops working once the previous key is dropped.
func TestResealSecretsCoversEverySealedColumn(t *testing.T) {
	st, ctx := db(t)
	rows, err := st.Pool().Query(ctx, `SELECT table_name || '.' || column_name
		FROM information_schema.columns
		WHERE table_schema = current_schema() AND data_type = 'bytea'
			AND (column_name LIKE '%\_ct' OR column_name = 'refresh_token')`)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) == 0 {
		t.Fatal("found no sealed columns")
	}
	for _, col := range stored {
		table, column, _ := strings.Cut(col, ".")
		selects := regexp.MustCompile(`\b` + column + `\s+FROM\s+` + table + `\b`)
		covered := false
		for _, c := range sealedColumns {
			covered = covered || selects.MatchString(c.query)
		}
		if !covered {
			t.Errorf("%s holds sealed values but is not in sealedColumns", col)
		}
	}
}

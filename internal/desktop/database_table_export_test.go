package desktop

import (
	"context"
	"errors"
	"strings"
	"testing"

	p "work-studio/pkg/agentprotocol"
)

func TestInsertPageHandshake(t *testing.T) {
	s := &Service{}
	value := "a'b"
	table := p.DBObject{Catalog: "db", Schema: "public", Name: "t", Type: "TABLE"}
	data := DatabaseInsertPage{Table: table, Columns: []p.DBColumn{{Name: "msg"}}, Rows: [][]*string{{&value}, {nil}}}
	var out strings.Builder
	var token string
	err := s.formatInsertPage(t.Context(), &out, data, func(key string) {
		token = key
		got, err := s.DatabaseReadInsertPage(key)
		if err != nil || got.Table != table || got.Columns[0].Name != "msg" || *got.Rows[0][0] != value || got.Rows[1][0] != nil {
			t.Fatal(got, err)
		}
		if _, err := s.DatabaseReadInsertPage("unknown"); !errors.Is(err, errInsertPageGone) {
			t.Fatal("unknown token was accepted")
		}
		go func() {
			for i, text := range []string{"INSERT INTO t VALUES ('a''b');\n", "INSERT INTO t VALUES (NULL);\n"} {
				if err := s.DatabaseWriteInsertPage(key, text, i == 0, ""); err != nil {
					t.Error(err)
				}
			}
		}()
	})
	if err != nil || out.String() != "INSERT INTO t VALUES ('a''b');\nINSERT INTO t VALUES (NULL);\n" {
		t.Fatal(out.String(), err)
	}
	if err := s.DatabaseWriteInsertPage(token, "duplicate", false, ""); !errors.Is(err, errInsertPageGone) {
		t.Fatal("completed page remained writable")
	}
}

func TestInsertPageFailureAndCancel(t *testing.T) {
	s := &Service{}
	var out strings.Builder
	err := s.formatInsertPage(t.Context(), &out, DatabaseInsertPage{}, func(key string) {
		go s.DatabaseWriteInsertPage(key, "", false, "invalid data")
	})
	if err == nil || err.Error() != "invalid data" || out.Len() != 0 {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err = s.formatInsertPage(ctx, &out, DatabaseInsertPage{}, func(string) { cancel() })
	if !errors.Is(err, context.Canceled) || len(s.insertPages) != 0 {
		t.Fatal("abandoned insert page", err)
	}
}

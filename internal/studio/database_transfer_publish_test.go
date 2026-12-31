package studio

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func exportTestSession(ctx context.Context) *Studio {
	link := &agentSession{ctx: ctx, databases: map[string]*databaseHandle{"export": {}}}
	return &Studio{agents: &agentConnections{localDB: link}}
}

// Keep the original file around so its ID cannot be reused. Selection
// tests call this before the first os.SameFile comparison.
func replaceDatabaseFileForTest(t *testing.T, path, body string) {
	t.Helper()
	original, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(body)) != original.Size() {
		t.Fatal("fixture needs a same-size replacement")
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, original.ModTime(), original.ModTime()); err != nil {
		t.Fatal(err)
	}
}

func TestDatabaseExportDestination(t *testing.T) {
	for _, scenario := range []string{"new", "overwrite", "appeared", "removed", "modified", "replaced", "cancelled"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			dir := t.TempDir()
			name := filepath.Join(dir, "选择的结果.csv")
			write := func(value string) {
				t.Helper()
				if err := os.WriteFile(name, []byte(value), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if scenario != "new" && scenario != "appeared" {
				write("original")
			}
			want := "exported"
			_, err := exportTestSession(ctx).exportDatabaseFile(ctx, name, "export", nil, func(_ context.Context, _ *databaseTransfer, f *os.File) error {
				if _, err := f.WriteString("exported"); err != nil {
					return err
				}
				switch scenario {
				case "appeared", "modified":
					want = "other writer"
					write(want)
				case "removed":
					if err := os.Remove(name); err != nil {
						t.Fatal(err)
					}
				case "replaced":
					want = "replaced"
					replaceDatabaseFileForTest(t, name, want)
				case "cancelled":
					want = "original"
					cancel()
				}
				return nil
			})
			success := scenario == "new" || scenario == "overwrite"
			if (err == nil) != success || scenario == "cancelled" && !errors.Is(err, context.Canceled) {
				t.Fatalf("export status: %v, wanted success %v", err, success)
			}
			raw, err := os.ReadFile(name)
			if scenario == "removed" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatal("recreated removed destination", err)
				}
			} else if err != nil || string(raw) != want {
				t.Fatalf("destination contents %q, wanted %q: %v", raw, want, err)
			}
			if parts, err := filepath.Glob(filepath.Join(dir, ".database-export-*")); err != nil || len(parts) != 0 {
				t.Error("temporary file leaked", parts, err)
			}
		})
	}
}

func TestDatabaseExportTemporaryFileReplaced(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "out.xlsx")
	ctx := t.Context()
	var part string
	abort := errors.New("writer stopped")
	_, err := exportTestSession(ctx).exportDatabaseFile(ctx, name, "export", nil, func(_ context.Context, _ *databaseTransfer, f *os.File) error {
		part = filepath.Join(dir, filepath.Base(f.Name()))
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(part, part+".moved"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(part, []byte("external"), 0600); err != nil {
			t.Fatal(err)
		}
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(part); err != nil || string(data) != "external" {
		t.Fatal("cleanup deleted a different file", err)
	}
	if _, err := os.Stat(name); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("published incomplete output", err)
	}
}

func TestDatabaseExportConcurrentWriters(t *testing.T) {
	for _, existing := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		name := filepath.Join(t.TempDir(), "out.json")
		if existing {
			if err := os.WriteFile(name, []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		started, finish, done := make(chan struct{}, 2), make(chan struct{}), make(chan error, 2)
		for _, value := range []string{"left", "right"} {
			go func() {
				_, err := exportTestSession(ctx).exportDatabaseFile(ctx, name, "export", nil, func(_ context.Context, _ *databaseTransfer, f *os.File) error {
					started <- struct{}{}
					select {
					case <-finish:
						_, err := f.WriteString(value)
						return err
					case <-ctx.Done():
						return ctx.Err()
					}
				})
				done <- err
			}()
		}
		for range 2 {
			select {
			case <-started:
			case err := <-done:
				t.Fatal("writer failed before finalization", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
		close(finish)
		a, b := <-done, <-done
		if (a == nil) == (b == nil) {
			t.Fatalf("existing=%t: expected one successful writer, got %v and %v", existing, a, b)
		}
		if raw, err := os.ReadFile(name); err != nil || (string(raw) != "left" && string(raw) != "right") {
			t.Fatalf("invalid final file: %q %v", raw, err)
		}
	}
}

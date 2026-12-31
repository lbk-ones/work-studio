package desktop

import (
	"context"
	"errors"
	"testing"

	"work-studio/internal/studio"
)

func TestDatabaseFilePreviewGrant(t *testing.T) {
	var service Service
	src := new(studio.DatabaseSource)
	parent := studio.DatabasePreview{Token: "selected"}
	next := studio.DatabasePreview{Token: "next"}
	if _, err := service.rememberPreview(t.Context(), "", src, parent); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := service.rememberPreview(ctx, parent.Token, src, next); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled preview registered", err)
	}
	if len(service.dbSources) != 1 || service.dbSources[parent.Token] != src {
		t.Fatal("cancelled preview replaced the selected file")
	}
	if _, err := service.rememberPreview(t.Context(), parent.Token, src, next); err != nil {
		t.Fatal(err)
	}
	service.DatabaseForgetFile(parent.Token)
	if service.dbSources[next.Token] == nil {
		t.Fatal("new sheet lost its own grant")
	}
	service.DatabaseForgetFile(next.Token)
	if _, err := service.rememberPreview(t.Context(), parent.Token, src, next); err == nil || len(service.dbSources) != 0 {
		t.Fatal("late sheet preview resurrected a closed file")
	}
}

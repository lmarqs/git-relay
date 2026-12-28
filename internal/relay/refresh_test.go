package relay

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
)

type fakeMirror struct {
	snapshot             Snapshot
	fetchErr, installErr error
	installed            []View
}

func (m *fakeMirror) Fetch(context.Context) (Snapshot, error) { return m.snapshot, m.fetchErr }

func (m *fakeMirror) Install(_ context.Context, v View) error {
	m.installed = append(m.installed, v)
	return m.installErr
}

// skippingSnapshot has a branch below agents/ that the view has to leave out.
func skippingSnapshot() Snapshot {
	return Snapshot{
		Upstream: "https://github.com/o/r",
		Head:     "main",
		Branches: map[string]string{"main": "m", "foo": "f", "agents/foo/bar": "b", "agents/fix": "x"},
	}
}

func TestRefreshInstallsView(t *testing.T) {
	m := &fakeMirror{snapshot: skippingSnapshot()}
	skipped, err := Refresh(t.Context(), m, "agents/")
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if want := []string{"foo/bar"}; !slices.Equal(skipped, want) {
		t.Errorf("skipped = %q, want %q", skipped, want)
	}
	if want := []View{ViewOf(skippingSnapshot(), "agents/")}; !reflect.DeepEqual(m.installed, want) {
		t.Errorf("installed %+v, want %+v", m.installed, want)
	}
}

func TestRefreshFailureInstallsNothing(t *testing.T) {
	t.Run("fetch", func(t *testing.T) {
		m := &fakeMirror{snapshot: skippingSnapshot(), fetchErr: ErrUnreachable}
		skipped, err := Refresh(t.Context(), m, "agents/")
		if !errors.Is(err, ErrUnreachable) || skipped != nil {
			t.Errorf("Refresh = %q, %v; want no skipped and ErrUnreachable", skipped, err)
		}
		if len(m.installed) != 0 {
			t.Errorf("installed %+v, want nothing", m.installed)
		}
	})
	t.Run("install", func(t *testing.T) {
		failure := errors.New("disk full")
		m := &fakeMirror{snapshot: skippingSnapshot(), installErr: failure}
		skipped, err := Refresh(t.Context(), m, "agents/")
		if !errors.Is(err, failure) || skipped != nil {
			t.Errorf("Refresh = %q, %v; want no skipped and %v", skipped, err, failure)
		}
	})
}

func TestRefreshWithoutUpstreamInstallsNothing(t *testing.T) {
	m := &fakeMirror{snapshot: Snapshot{Head: "main"}}
	skipped, err := Refresh(t.Context(), m, "agents/")
	if err != nil || skipped != nil {
		t.Errorf("Refresh = %q, %v; want nothing", skipped, err)
	}
	if len(m.installed) != 0 {
		t.Errorf("installed %+v, want nothing", m.installed)
	}
}

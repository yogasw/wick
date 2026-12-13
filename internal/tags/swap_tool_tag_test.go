package tags

import (
	"context"
	"testing"

	"github.com/yogasw/wick/pkg/tool"
)

// A row seeded under an old DefaultTags moves to the new tag once; after
// that (or after an admin removed the old tag) the swap leaves it alone.
func TestSwapToolTag(t *testing.T) {
	ctx := context.Background()
	svc := NewService(newTagsSQLite(t))
	path := "/connectors/notif"
	if err := svc.EnsureToolDefaultTags(ctx, path, []tool.DefaultTag{Connector, Communication}); err != nil {
		t.Fatal(err)
	}
	names := func() map[string]bool {
		links, err := svc.repo.ListToolTags(ctx, []string{path})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, l := range links {
			ts, _ := svc.repo.TagsByIDs(ctx, []string{l.TagID})
			for _, tg := range ts {
				out[tg.Name] = true
			}
		}
		return out
	}
	for i := 0; i < 2; i++ {
		if err := svc.SwapToolTag(ctx, path, Communication.Name, Platform); err != nil {
			t.Fatal(err)
		}
		got := names()
		if !got["Platform"] || got["Communication"] || !got["Connector"] || len(got) != 2 {
			t.Fatalf("run %d: tags = %v", i, got)
		}
	}
	// Admin unlinks Platform afterwards: the swap does not bring it back.
	pt, _ := svc.repo.GetTagByName(ctx, "Platform")
	_ = svc.repo.UnlinkToolTag(ctx, path, pt.ID)
	if err := svc.SwapToolTag(ctx, path, Communication.Name, Platform); err != nil {
		t.Fatal(err)
	}
	if names()["Platform"] {
		t.Fatal("swap re-linked a tag the admin removed")
	}
}

func TestMigrateDefaultTags(t *testing.T) {
	ctx := t.Context()
	svc := NewService(newTagsSQLite(t))
	for _, tc := range []struct {
		path  string
		extra bool
	}{{"/old", false}, {"/custom", true}} {
		old := []tool.DefaultTag{Connector, System}
		if tc.extra {
			old = append(old, Communication)
		}
		defaults := []tool.DefaultTag{Connector, Platform}
		for _, seed := range [][]tool.DefaultTag{old, defaults} {
			if err := svc.EnsureToolDefaultTags(ctx, tc.path, seed); err != nil {
				t.Fatal(err)
			}
		}
		for range 2 {
			if err := svc.MigrateDefaultTags(ctx, tc.path, []string{System.Name, Connector.Name}, defaults); err != nil {
				t.Fatal(err)
			}
		}
		for name, want := range map[string]bool{System.Name: tc.extra, Connector.Name: true, Platform.Name: !tc.extra} {
			tag, err := svc.repo.GetTagByName(ctx, name)
			if err != nil {
				t.Fatal(err)
			}
			got, err := svc.repo.ToolHasTag(ctx, tc.path, tag.ID)
			if err != nil || got != want {
				t.Fatalf("%s %s got %v err %v", tc.path, name, got, err)
			}
		}
	}
}

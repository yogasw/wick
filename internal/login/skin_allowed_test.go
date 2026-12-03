package login

import (
	"testing"

	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/pkg/ui"
)

func TestSkinAllowed(t *testing.T) {
	me := &entity.User{ID: "user-a"}
	resolved := func(id string) ui.Theme { return ui.Theme{ID: id} }
	cases := []struct {
		name string
		id   string
		t    ui.Theme
		user *entity.User
		want bool
	}{
		{"built-in", "github-dark", ui.Theme{ID: "github-dark"}, me, true},
		{"empty", "", ui.Theme{}, nil, true},
		{"global skin", "skin:g:space", resolved("skin:g:space"), nil, true},
		{"own skin", "skin:u:user-a:space", resolved("skin:u:user-a:space"), me, true},
		{"someone else's skin", "skin:u:user-b:space", resolved("skin:u:user-b:space"), me, false},
		{"owner prefix trick", "skin:u:user-ab:space", resolved("skin:u:user-ab:space"), me, false},
		{"guest personal skin", "skin:u:user-a:space", resolved("skin:u:user-a:space"), nil, false},
		{"unresolved skin", "skin:g:gone", ui.Theme{}, me, false},
		{"disabled → base", "skin:g:space", ui.Theme{ID: "github-dark"}, me, false},
	}
	for _, c := range cases {
		if got := skinAllowed(c.id, c.t, c.user); got != c.want {
			t.Errorf("%s: skinAllowed = %v, want %v", c.name, got, c.want)
		}
	}
}

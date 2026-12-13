package view

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/yogasw/wick/internal/pkg/ui"
)

// Inside a frame the Team app shows only the chat: the roster sidebar
// and its open buttons are hidden. A normal page keeps them.
func TestAgentsApp_EmbeddedHidesRoster(t *testing.T) {
	vm := AgentsAppVM{Base: "/tools/agents", AssetURL: "/x.js"}
	var buf bytes.Buffer
	if err := AgentsApp(vm).Render(ui.WithEmbedded(context.Background(), true), &buf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "data-embedded-chat-only") {
		t.Error("embedded render should hide the roster")
	}
	buf.Reset()
	if err := AgentsApp(vm).Render(context.Background(), &buf); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "data-embedded-chat-only") {
		t.Error("top-level render must keep the roster")
	}
}

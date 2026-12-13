package main

import (
	"context"
	"encoding/json"
	"time"

	"github.com/yogasw/wick/pkg/plugin/host"
	"github.com/yogasw/wick/pkg/plugin/proto/hostpb"
)

func readyTopic(id string) string { return "ready/" + id }

// Delivery is best-effort. A watch can poll status as a fallback after
// host restarts, missed events, or if the upload wins the registration race.
func publishReady(id string) {
	h, err := host.FromEnv()
	if err != nil {
		return
	}
	args, _ := json.Marshal(map[string]any{
		"topic":   readyTopic(id),
		"payload": map[string]any{"id": id, "ready": true},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _ = h.Invoke(ctx, &hostpb.InvokeRequest{Method: "events.publish", ArgsJson: args})
}

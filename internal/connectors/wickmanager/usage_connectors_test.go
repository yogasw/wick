package wickmanager

import "testing"

func TestUsageConnectorsOpRegistered(t *testing.T) {
	for _, op := range usageOps(&handlers{}) {
		if op.Key == "usage_connectors" {
			if op.Destructive {
				t.Fatal("usage_connectors is a report, not destructive")
			}
			return
		}
	}
	t.Fatal("usage_connectors op missing")
}

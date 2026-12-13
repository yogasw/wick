package slack

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const searchReply = `{"ok":true,"messages":{"total":5,"paging":{"pages":1},"matches":[
{"channel":{"id":"C01TESTCHAN","name":"ops"},"ts":"1767225600.000100","user":"U01TESTUSER","permalink":"https://acme.slack.com/archives/C01TESTCHAN/p1767225600000100?thread_ts=1767220000.000100","text":"reply in thread"},
{"channel":{"id":"C01TESTCHAN","name":"ops"},"ts":"1767220000.000100","user":"U01TESTUSER","permalink":"https://acme.slack.com/archives/C01TESTCHAN/p1767220000000100","text":"parent of the same thread"},
{"channel":{"id":"D01TESTDM","name":"U01TESTUSER","is_im":true},"ts":"1767210000.000100","permalink":"https://acme.slack.com/archives/D01TESTDM/p1767210000000100","text":"private dm"},
{"channel":{"id":"G01TESTMP","name":"mpdm-a--b-1","is_mpim":true},"ts":"1767200000.000100","text":"group dm"},
{"channel":{"id":"C02TESTCHAN","name":"general"},"ts":"1767190000.000100","username":"somebot","permalink":"https://acme.slack.com/archives/C02TESTCHAN/p1767190000000100","text":"` + "ééé" + `"}
]}}`

func searchServer(t *testing.T, gotQuery *string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.True(t, strings.HasSuffix(r.URL.Path, "/search.messages"))
		*gotQuery = r.URL.Query().Get("query")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(searchReply))
	}))
	t.Cleanup(srv.Close)
	withBaseURL(t, srv.URL)
}

func TestSearchMessagesDropsDMsAndCollapsesThreads(t *testing.T) {
	var q string
	searchServer(t, &q)
	out, err := searchMessages(newCtxWithInput(t, map[string]string{"query": "timeout", "after": "2026-01-01"}))
	require.NoError(t, err)
	assert.Equal(t, "timeout after:2026-01-01", q)
	m := out.(map[string]any)
	assert.Equal(t, 5, m["total"])
	res := m["results"].([]map[string]any)
	require.Len(t, res, 2)
	assert.Equal(t, "reply in thread", res[0]["text"])
	assert.Equal(t, "2026-01-01T00:00:00Z", res[0]["date"])
	assert.Equal(t, "C02TESTCHAN", res[1]["channel_id"])
	assert.Equal(t, "somebot", res[1]["user"])
}

func TestSearchMessagesAllowlistAndCount(t *testing.T) {
	var q string
	searchServer(t, &q)
	out, err := searchMessages(newCtxWithInput(t, map[string]string{"query": "x", "channels": "#general"}))
	require.NoError(t, err)
	res := out.(map[string]any)["results"].([]map[string]any)
	require.Len(t, res, 1)
	assert.Equal(t, "general", res[0]["channel"])

	out, err = searchMessages(newCtxWithInput(t, map[string]string{"query": "x", "count": "1"}))
	require.NoError(t, err)
	assert.Len(t, out.(map[string]any)["results"].([]map[string]any), 1)
}

func TestSearchMessagesRejectsBadInput(t *testing.T) {
	_, err := searchMessages(newCtxWithInput(t, map[string]string{"query": " "}))
	assert.Error(t, err)
	_, err = searchMessages(newCtxWithInput(t, map[string]string{"query": "x", "after": "01-01-2026"}))
	assert.Error(t, err)
}

func TestTruncateRunesKeepsRunesWhole(t *testing.T) {
	assert.Equal(t, "éé...", truncateRunes("ééé", 2))
	assert.Equal(t, "ab", truncateRunes("ab", 2))
}

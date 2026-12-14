package slack

import (
	"testing"

	slackgo "github.com/slack-go/slack"
)

func TestAttachmentsText(t *testing.T) {
	cases := []struct {
		name string
		in   []slackgo.Attachment
		want string
	}{
		{"none", nil, ""},
		{"text and pretext", []slackgo.Attachment{{Pretext: ":resolved: #100", Text: " Resolved by A "}}, ":resolved: #100\nResolved by A"},
		{"fallback only when empty", []slackgo.Attachment{{Fallback: "closed #7"}}, "closed #7"},
		{"fallback skipped when text set", []slackgo.Attachment{{Text: "x", Fallback: "y"}}, "x"},
		{"fields", []slackgo.Attachment{{Fields: []slackgo.AttachmentField{{Title: "Status", Value: "Closed"}}}}, "Status\nClosed"},
		{"two attachments", []slackgo.Attachment{{Title: "a"}, {Title: "b"}}, "a\nb"},
	}
	for _, c := range cases {
		if got := attachmentsText(c.in); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

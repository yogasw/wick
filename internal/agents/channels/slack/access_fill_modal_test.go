package slack

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/yogasw/wick/internal/accessreq"
)

func fillAccessView() accessreq.View {
	v := sampleAccessView()
	v.Items[0].Fill = []string{"authorization"}
	v.Items[0].Modes = []string{"once"}
	return v
}

func modalJSON(t *testing.T, m map[string]any) string {
	t.Helper()
	if _, err := toModalRequest(m); err != nil {
		t.Fatalf("modal: %v", err)
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func TestFillCardOpensFormInsteadOfConfirm(t *testing.T) {
	b, _ := json.Marshal(accessCardBlocks(fillAccessView()))
	s := string(b)
	if !strings.Contains(s, accessFillApprove) || !strings.Contains(s, "Fill in \\u0026 approve") {
		t.Fatal("a card asking for values needs the fill button")
	}
	if strings.Contains(s, accessApproveAll) {
		t.Fatal("the plain approve button cannot carry the values")
	}
	b, _ = json.Marshal(accessCardBlocks(sampleAccessView()))
	if strings.Contains(string(b), accessFillApprove) {
		t.Fatal("no fill button when nothing asks for values")
	}
}

func TestFillPicksShowInputsAndHideNote(t *testing.T) {
	v := fillAccessView()
	s := modalJSON(t, reviewModalWith(v, "r|C1|1.2", fillPicks(v)))
	if !strings.Contains(s, accessFillBlockPfx+"i1|authorization") || !strings.Contains(s, `"initial_option"`) {
		t.Fatal("fill approve opens with Once picked and the box showing")
	}
	if strings.Contains(s, accessNoteBlock) {
		t.Fatal("deny note shown while approving")
	}
	s = modalJSON(t, reviewModalWith(v, "r|C1|1.2", map[string]string{"i1": accessreq.ModeDeny}))
	if !strings.Contains(s, accessNoteBlock) || strings.Contains(s, accessFillBlockPfx) {
		t.Fatal("a deny shows the note and drops the fill box")
	}
	s = modalJSON(t, reviewModal(v, "r|C1|1.2"))
	if strings.Contains(s, accessNoteBlock) || strings.Contains(s, accessFillBlockPfx) || !strings.Contains(s, "Approving asks you to fill in authorization") {
		t.Fatal("nothing picked: no note, no box, a hint about the value")
	}
}

func TestStatePicksReadsRadios(t *testing.T) {
	values := map[string]any{
		accessItemBlockPfx + "i1": map[string]any{"mode": map[string]any{"selected_option": map[string]any{"value": "deny"}}},
		accessNoteBlock:           map[string]any{"text": map[string]any{"value": "x"}},
	}
	p := statePicks(values)
	if p["i1"] != "deny" || len(p) != 1 {
		t.Fatalf("picks = %v", p)
	}
}

func TestBulkNoteOnlyOnDeny(t *testing.T) {
	v := longAccessView(20)
	if strings.Contains(modalJSON(t, reviewModal(v, "r|C1|1.2")), accessNoteBlock) {
		t.Fatal("bulk note shown before a deny")
	}
	if !strings.Contains(modalJSON(t, reviewModalWith(v, "r|C1|1.2", map[string]string{accessAllBlock: accessreq.ModeDeny})), accessNoteBlock) {
		t.Fatal("bulk deny lost the note")
	}
}

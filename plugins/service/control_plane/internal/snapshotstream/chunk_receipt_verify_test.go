package snapshotstream

import (
	"context"
	"testing"
	"time"
)

func TestHistoricalChunkReceiptIsNotCurrentAuthorization(t *testing.T) {
	p, intent := prepareBaselineTest(t, 2*ChunkBytes)
	ctx := t.Context()
	m, d, err := InspectChunkedBaseline(ctx, p, intent, func(context.Context, BaselineIntent) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	key := baselineTestAuthority(t)
	f := &chunkFixture{key: key, now: time.Now().Add(-time.Hour), done: map[int]string{}}
	for i, h := range m.ChunkSHA256s {
		f.done[i] = h
	}
	receipt, err := f.Commit(ctx, m, d)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyHistoricalChunkReceipt(&key.PublicKey, intent, m, d, receipt); err != nil {
		t.Fatal(err)
	}
	if err := verifyChunkReceipt(time.Now(), &key.PublicKey, m, d, receipt); err == nil {
		t.Fatal("historical receipt accepted as live")
	}
	altered := m
	altered.Generation++
	if err := VerifyHistoricalChunkReceipt(&key.PublicKey, intent, altered, d, receipt); err == nil {
		t.Fatal("historical receipt accepted wrong manifest")
	}
}

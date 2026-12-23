package logicalmerge

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/yogasw/wick/pkg/replica"
	"sync"
)

// LogicalJournal persists exact ciphertext outbox and inbox cursor separately
// from the application DB. Only exact receipt verification can acknowledge a
// publication. A crash after detached Apply and before cursor CAS is safe:
// the exact received event is replayed idempotently.
type LogicalJournal struct {
	db                      *sql.DB
	graph, workspace, actor string
	mu                      sync.Mutex
}
type LogicalPublicationReceipt struct {
	Node    string         `json:"node"`
	Cursor  uint64         `json:"cursor"`
	Receipt LogicalReceipt `json:"receipt"`
}
type PendingLogical struct {
	ID   string
	Data OutgoingLogical
}

var ErrLogicalJournal = errors.New("logical journal requires reconciliation")

const logicalJournalSchema = `CREATE TABLE IF NOT EXISTS main.logical_journal_scope (singleton INTEGER PRIMARY KEY CHECK(singleton=1),graph TEXT NOT NULL,workspace TEXT NOT NULL,actor TEXT NOT NULL,cursor INTEGER NOT NULL CHECK(cursor>=0));
CREATE TABLE IF NOT EXISTS main.logical_journal_outbox (ordinal INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT UNIQUE NOT NULL, outgoing BLOB NOT NULL, receipts BLOB);
CREATE TABLE IF NOT EXISTS main.logical_journal_inbox (cursor INTEGER PRIMARY KEY, id TEXT UNIQUE NOT NULL, delivery BLOB NOT NULL, content BLOB NOT NULL, envelope BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS main.logical_journal_slots (slot TEXT PRIMARY KEY, id TEXT UNIQUE NOT NULL);
CREATE TABLE IF NOT EXISTS main.logical_journal_core_acks (id TEXT PRIMARY KEY, cursor INTEGER NOT NULL UNIQUE, receipt_digest TEXT NOT NULL);`

func OpenLogicalJournal(ctx context.Context, db *sql.DB, graph, workspace, actor string) (*LogicalJournal, error) {
	if db == nil || !digest(graph) || !validID(workspace) || !validID(actor) {
		return nil, ErrLogicalJournal
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT type,name FROM main.sqlite_master WHERE substr(name,1,7)<>'sqlite_'`)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for rows.Next() {
		var kind, name string
		if err = rows.Scan(&kind, &name); err != nil || kind != "table" || (name != "logical_journal_scope" && name != "logical_journal_outbox" && name != "logical_journal_inbox" && name != "logical_journal_slots" && name != "logical_journal_core_acks") {
			rows.Close()
			return nil, ErrLogicalJournal
		}
		seen[name] = true
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err = rows.Close(); err != nil {
		return nil, err
	}
	if len(seen) != 0 && !(seen["logical_journal_scope"] && seen["logical_journal_outbox"] && seen["logical_journal_inbox"] && (len(seen) >= 3 && len(seen) <= 5)) {
		return nil, ErrLogicalJournal
	}
	if _, err = tx.ExecContext(ctx, logicalJournalSchema); err != nil {
		return nil, err
	}
	var g, w, a string
	err = tx.QueryRowContext(ctx, `SELECT graph,workspace,actor FROM main.logical_journal_scope WHERE singleton=1`).Scan(&g, &w, &a)
	if errors.Is(err, sql.ErrNoRows) && len(seen) == 0 {
		_, err = tx.ExecContext(ctx, `INSERT INTO main.logical_journal_scope VALUES(1,?,?,?,0)`, graph, workspace, actor)
	} else if err == nil && (g != graph || w != workspace || a != actor) {
		return nil, ErrLogicalJournal
	}
	if err != nil {
		return nil, err
	}
	// Upgrade the old isolated three-table journal in-place without discarding
	// any ciphertext. A previously forked slot aborts the entire migration.
	if len(seen) != 0 && !seen["logical_journal_slots"] {
		r, e := tx.QueryContext(ctx, `SELECT id,outgoing FROM main.logical_journal_outbox`)
		if e != nil {
			return nil, e
		}
		type pair struct{ id, slot string }
		var pairs []pair
		for r.Next() {
			var id string
			var raw []byte
			if e = r.Scan(&id, &raw); e != nil || len(raw) > 256<<10 || len(pairs) >= maxEvents {
				r.Close()
				return nil, ErrLogicalJournal
			}
			var o OutgoingLogical
			if json.Unmarshal(raw, &o) != nil {
				r.Close()
				return nil, ErrLogicalJournal
			}
			m, e := ValidateOutgoingLogical(o, graph, workspace, actor)
			if e != nil || m.RevisionID != id {
				r.Close()
				return nil, ErrLogicalJournal
			}
			pairs = append(pairs, pair{id, revisionSlot(m.Revision)})
		}
		if e = r.Err(); e != nil {
			r.Close()
			return nil, e
		}
		if e = r.Close(); e != nil {
			return nil, e
		}
		for _, p := range pairs {
			if _, e = tx.ExecContext(ctx, `INSERT INTO main.logical_journal_slots VALUES(?,?)`, p.slot, p.id); e != nil {
				return nil, ErrLogicalJournal
			}
		}
	}
	var records, slots, links int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM main.logical_journal_outbox`).Scan(&records); err != nil {
		return nil, err
	}
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM main.logical_journal_slots`).Scan(&slots); err != nil {
		return nil, err
	}
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM main.logical_journal_slots s JOIN main.logical_journal_outbox o ON o.id=s.id`).Scan(&links); err != nil || records != slots || slots != links || records > maxEvents {
		return nil, ErrLogicalJournal
	}
	var acks, joined int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM main.logical_journal_core_acks`).Scan(&acks); err != nil || acks > maxEvents {
		return nil, ErrLogicalJournal
	}
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM main.logical_journal_core_acks a JOIN main.logical_journal_inbox i ON a.id=i.id AND a.cursor=i.cursor JOIN main.logical_journal_scope s ON a.cursor<=s.cursor`).Scan(&joined); err != nil || acks != joined {
		return nil, ErrLogicalJournal
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return &LogicalJournal{db: db, graph: graph, workspace: workspace, actor: actor}, nil
}
func (j *LogicalJournal) Enqueue(ctx context.Context, o OutgoingLogical) (string, error) {
	if j == nil {
		return "", ErrLogicalJournal
	}
	p, err := ValidateOutgoingLogical(o, j.graph, j.workspace, j.actor)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(o)
	if err != nil || len(raw) > 256<<10 {
		return "", ErrLogicalJournal
	}
	id := p.RevisionID
	j.mu.Lock()
	defer j.mu.Unlock()
	tx, err := j.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var old []byte
	err = tx.QueryRowContext(ctx, `SELECT outgoing FROM main.logical_journal_outbox WHERE id=?`, id).Scan(&old)
	if err == nil {
		if !bytes.Equal(old, raw) {
			return "", ErrLogicalJournal
		}
		var reserved string
		if e := tx.QueryRowContext(ctx, `SELECT id FROM main.logical_journal_slots WHERE slot=?`, revisionSlot(p.Revision)).Scan(&reserved); e != nil || reserved != id {
			return "", ErrLogicalJournal
		}
		return id, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	var other string
	if e := tx.QueryRowContext(ctx, `SELECT id FROM main.logical_journal_slots WHERE slot=?`, revisionSlot(p.Revision)).Scan(&other); e == nil || !errors.Is(e, sql.ErrNoRows) {
		return "", ErrLogicalJournal
	}
	var n int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM main.logical_journal_outbox`).Scan(&n); err != nil || n >= maxEvents {
		return "", ErrLogicalJournal
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO main.logical_journal_outbox(id,outgoing) VALUES(?,?)`, id, raw); err != nil {
		return "", err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO main.logical_journal_slots VALUES(?,?)`, revisionSlot(p.Revision), id); err != nil {
		return "", ErrLogicalJournal
	}
	return id, tx.Commit()
}
func (j *LogicalJournal) Pending(ctx context.Context) (*PendingLogical, error) {
	if j == nil {
		return nil, ErrLogicalJournal
	}
	var id string
	var raw []byte
	err := j.db.QueryRowContext(ctx, `SELECT id,outgoing FROM main.logical_journal_outbox WHERE receipts IS NULL ORDER BY ordinal LIMIT 1`).Scan(&id, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil || len(raw) > 256<<10 {
		return nil, ErrLogicalJournal
	}
	var o OutgoingLogical
	if json.Unmarshal(raw, &o) != nil {
		return nil, ErrLogicalJournal
	}
	canon, err := json.Marshal(o)
	p, e := ValidateOutgoingLogical(o, j.graph, j.workspace, j.actor)
	if err != nil || e != nil || !bytes.Equal(canon, raw) || p.RevisionID != id {
		return nil, ErrLogicalJournal
	}
	return &PendingLogical{id, o}, nil
}
func (j *LogicalJournal) Acknowledge(ctx context.Context, p PendingLogical, receipts []LogicalPublicationReceipt, pin *ecdsa.PublicKey) error {
	if j == nil {
		return ErrLogicalJournal
	}
	manifest, err := ValidateOutgoingLogical(p.Data, j.graph, j.workspace, j.actor)
	if err != nil || p.ID != manifest.RevisionID || len(receipts) != len(manifest.Recipients) {
		return ErrLogicalJournal
	}
	for i, r := range receipts {
		rec := manifest.Recipients[i]
		if r.Node != rec.Node {
			return ErrLogicalJournal
		}
		d := LogicalDelivery{Cursor: r.Cursor, GraphID: j.graph, Revision: manifest.Revision, RevisionID: p.ID, ManifestSHA256: fingerprint([]byte(p.Data.Manifest)), CipherBytes: manifest.CipherBytes, Recipient: rec, Receipt: r.Receipt}
		grant := Recipient{Node: rec.Node, RecoveryFingerprint: rec.RecoveryFingerprint, GrantEpoch: rec.GrantEpoch}
		if VerifyLogicalDelivery(d, j.graph, j.workspace, grant, pin) != nil {
			return ErrLogicalJournal
		}
	}
	raw, err := json.Marshal(p.Data)
	record, e := json.Marshal(receipts)
	if err != nil || e != nil {
		return ErrLogicalJournal
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	tx, err := j.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var previous, ack []byte
	if err = tx.QueryRowContext(ctx, `SELECT outgoing,receipts FROM main.logical_journal_outbox WHERE id=?`, p.ID).Scan(&previous, &ack); err != nil || !bytes.Equal(previous, raw) {
		return ErrLogicalJournal
	}
	if len(ack) > 0 {
		if !bytes.Equal(ack, record) {
			return ErrLogicalJournal
		}
		return tx.Commit()
	}
	var first string
	if err = tx.QueryRowContext(ctx, `SELECT id FROM main.logical_journal_outbox WHERE receipts IS NULL ORDER BY ordinal LIMIT 1`).Scan(&first); err != nil || first != p.ID {
		return ErrLogicalJournal
	}
	changed, err := tx.ExecContext(ctx, `UPDATE main.logical_journal_outbox SET receipts=? WHERE id=? AND receipts IS NULL`, record, p.ID)
	if err != nil {
		return err
	}
	n, err := changed.RowsAffected()
	if err != nil || n != 1 {
		return ErrLogicalJournal
	}
	return tx.Commit()
}
func (j *LogicalJournal) Cursor(ctx context.Context) (uint64, error) {
	if j == nil {
		return 0, ErrLogicalJournal
	}
	var n uint64
	err := j.db.QueryRowContext(ctx, `SELECT cursor FROM main.logical_journal_scope WHERE singleton=1`).Scan(&n)
	if err != nil || n > 4096 {
		return 0, ErrLogicalJournal
	}
	return n, nil
}

// Advance verifies receipt and calls the trusted local applied-head fence.
// The callback must check the exact event was durably accepted by the ledger
// or safely quarantined as conflict. It is not permission to update live DB.
func (j *LogicalJournal) Advance(ctx context.Context, previous uint64, d LogicalDelivery, grant Recipient, pin *ecdsa.PublicKey, applied func(context.Context, Event) error) error {
	if j == nil || applied == nil || d.Cursor != previous+1 || grant.Node != j.actor || VerifyLogicalDelivery(d, j.graph, j.workspace, grant, pin) != nil {
		return ErrLogicalJournal
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	artifact, err := j.Inbox(ctx, d.RevisionID)
	if err != nil || artifact.Delivery.Receipt != d.Receipt || artifact.Delivery.Cursor != d.Cursor {
		return ErrLogicalJournal
	}
	if applied(ctx, Event{ID: d.RevisionID, Revision: d.Revision}) != nil {
		return ErrLogicalJournal
	}
	r, err := j.db.ExecContext(ctx, `UPDATE main.logical_journal_scope SET cursor=? WHERE singleton=1 AND cursor=?`, d.Cursor, previous)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil || n != 1 {
		return ErrLogicalJournal
	}
	return nil
}

// InboxArtifact holds only ciphertext and the authenticated delivery metadata.
// No credential plaintext is persisted. This state is separate from the
// detached metadata projection and survives ambiguous apply/advance crashes.
type InboxArtifact struct {
	Delivery          LogicalDelivery
	Content, Envelope []byte
}

func (j *LogicalJournal) StageReceived(ctx context.Context, d LogicalDelivery, grant Recipient, pin *ecdsa.PublicKey, content, envelope []byte) error {
	if j == nil || grant.Node != j.actor || VerifyLogicalDelivery(d, j.graph, j.workspace, grant, pin) != nil || VerifyLogicalDownload(d, content, envelope) != nil {
		return ErrLogicalJournal
	}
	raw, err := json.Marshal(d)
	if err != nil || len(raw) > 8192 {
		return ErrLogicalJournal
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	tx, err := j.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var dr, b, w []byte
	err = tx.QueryRowContext(ctx, `SELECT delivery,content,envelope FROM main.logical_journal_inbox WHERE cursor=? AND id=?`, d.Cursor, d.RevisionID).Scan(&dr, &b, &w)
	if err == nil {
		if !bytes.Equal(dr, raw) || !bytes.Equal(b, content) || !bytes.Equal(w, envelope) {
			return ErrLogicalJournal
		}
		return tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var cursor uint64
	if err = tx.QueryRowContext(ctx, `SELECT cursor FROM main.logical_journal_scope WHERE singleton=1`).Scan(&cursor); err != nil || d.Cursor != cursor+1 {
		return ErrLogicalJournal
	}
	if content == nil {
		content = []byte{}
	}
	if envelope == nil {
		envelope = []byte{}
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO main.logical_journal_inbox(cursor,id,delivery,content,envelope) VALUES(?,?,?,?,?)`, d.Cursor, d.RevisionID, raw, content, envelope); err != nil {
		return err
	}
	return tx.Commit()
}
func (j *LogicalJournal) Inbox(ctx context.Context, id string) (InboxArtifact, error) {
	if j == nil || !digest(id) {
		return InboxArtifact{}, ErrLogicalJournal
	}
	var raw, b, w []byte
	if err := j.db.QueryRowContext(ctx, `SELECT delivery,content,envelope FROM main.logical_journal_inbox WHERE id=?`, id).Scan(&raw, &b, &w); err != nil || len(raw) > 8192 || len(b) > replica.MaxDefinitionCipher || len(w) > 4096 {
		return InboxArtifact{}, ErrLogicalJournal
	}
	var d LogicalDelivery
	if json.Unmarshal(raw, &d) != nil || d.RevisionID != id {
		return InboxArtifact{}, ErrLogicalJournal
	}
	c, err := json.Marshal(d)
	if err != nil || !bytes.Equal(c, raw) || VerifyLogicalDownload(d, b, w) != nil {
		return InboxArtifact{}, ErrLogicalJournal
	}
	return InboxArtifact{d, b, w}, nil
}

func revisionSlot(r Revision) string {
	raw, _ := json.Marshal([]any{r.Workspace, r.Actor, r.Key.Dataset, r.Key.ID, r.Seq})
	return fingerprint(raw)
}

// FindCapture returns the original exact sealed publication for a previously
// reserved local actor/record/sequence. A changed draft on the same slot is
// rejected; a retry never re-encrypts the logical revision or creates a fork.
func (j *LogicalJournal) FindCapture(ctx context.Context, draft Revision) (*PendingLogical, error) {
	if j == nil || draft.Workspace != j.workspace || draft.Actor != j.actor || draft.BlobSHA != "" || draft.Deleted || !keyValid(draft.Key) || draft.Seq == 0 {
		return nil, ErrLogicalJournal
	}
	var id string
	var raw []byte
	e := j.db.QueryRowContext(ctx, `SELECT o.id,o.outgoing FROM main.logical_journal_slots s JOIN main.logical_journal_outbox o ON o.id=s.id WHERE s.slot=?`, revisionSlot(draft)).Scan(&id, &raw)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, nil
	}
	if e != nil || len(raw) > 256<<10 {
		return nil, ErrLogicalJournal
	}
	var o OutgoingLogical
	if json.Unmarshal(raw, &o) != nil {
		return nil, ErrLogicalJournal
	}
	p, e := ValidateOutgoingLogical(o, j.graph, j.workspace, j.actor)
	if e != nil || p.RevisionID != id {
		return nil, ErrLogicalJournal
	}
	r := p.Revision
	r.BlobSHA = ""
	if len(r.Parents) == 0 {
		r.Parents = nil
	}
	if len(draft.Parents) == 0 {
		draft.Parents = nil
	}
	a, _ := json.Marshal(r)
	b, _ := json.Marshal(draft)
	if !bytes.Equal(a, b) {
		return nil, ErrLogicalJournal
	}
	return &PendingLogical{id, o}, nil
}

// CoreAcknowledged is a progress marker only. It never confers permission.
// The exact core receipt and detached cursor must match the stored artifact.
func (j *LogicalJournal) CoreAcknowledged(ctx context.Context, d LogicalDelivery) (bool, error) {
	if j == nil || !digest(d.RevisionID) {
		return false, ErrLogicalJournal
	}
	raw, e := json.Marshal(d.Receipt)
	if e != nil {
		return false, ErrLogicalJournal
	}
	var cursor uint64
	var receipt string
	e = j.db.QueryRowContext(ctx, `SELECT cursor,receipt_digest FROM main.logical_journal_core_acks WHERE id=?`, d.RevisionID).Scan(&cursor, &receipt)
	if errors.Is(e, sql.ErrNoRows) {
		return false, nil
	}
	if e != nil || cursor != d.Cursor || receipt != fingerprint(raw) {
		return false, ErrLogicalJournal
	}
	return true, nil
}

// AcknowledgeCore persists exact progress only after a successful independently
// verified core apply. A crash before this write replays the idempotent CAS.
func (j *LogicalJournal) AcknowledgeCore(ctx context.Context, d LogicalDelivery, status string) error {
	if j == nil || (status != "applied" && status != "duplicate") {
		return ErrLogicalJournal
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	a, e := j.Inbox(ctx, d.RevisionID)
	if e != nil || a.Delivery.Cursor != d.Cursor || a.Delivery.Receipt != d.Receipt {
		return ErrLogicalJournal
	}
	cursor, e := j.Cursor(ctx)
	if e != nil || d.Cursor > cursor {
		return ErrLogicalJournal
	}
	raw, e := json.Marshal(d.Receipt)
	if e != nil {
		return ErrLogicalJournal
	}
	_, e = j.db.ExecContext(ctx, `INSERT OR IGNORE INTO main.logical_journal_core_acks(id,cursor,receipt_digest) VALUES(?,?,?)`, d.RevisionID, d.Cursor, fingerprint(raw))
	if e != nil {
		return e
	}
	ok, e := j.CoreAcknowledged(ctx, d)
	if e != nil || !ok {
		return ErrLogicalJournal
	}
	return nil
}

// NextActorSequence authenticates all retained self deliveries for this
// stable record before allocating a new exact capture slot. Call only after
// detached catch-up; no gap, unacknowledged outbox or history reset is allowed.
func (j *LogicalJournal) NextActorSequence(ctx context.Context, k Key, pin *ecdsa.PublicKey, policy func(context.Context, LogicalDelivery) (Recipient, error)) (uint64, error) {
	if j == nil || !replica.LogicalMetadataKey(k) || pin == nil || policy == nil {
		return 0, ErrLogicalJournal
	}
	if p, e := j.Pending(ctx); e != nil || p != nil {
		return 0, ErrLogicalJournal
	}
	rows, e := j.db.QueryContext(ctx, `SELECT delivery FROM main.logical_journal_inbox ORDER BY cursor LIMIT ?`, maxEvents+1)
	if e != nil {
		return 0, e
	}
	defer rows.Close()
	var seq uint64
	seen := 0
	for rows.Next() {
		var raw []byte
		if e = rows.Scan(&raw); e != nil || len(raw) > 8192 {
			return 0, ErrLogicalJournal
		}
		seen++
		if seen > maxEvents {
			return 0, ErrLogicalJournal
		}
		var d LogicalDelivery
		if json.Unmarshal(raw, &d) != nil {
			return 0, ErrLogicalJournal
		}
		canon, e := json.Marshal(d)
		if e != nil || !bytes.Equal(raw, canon) {
			return 0, ErrLogicalJournal
		}
		if d.Revision.Key != k || d.Revision.Actor != j.actor {
			continue
		}
		grant, e := policy(ctx, d)
		if e != nil || grant.Node != j.actor || VerifyLogicalDelivery(d, j.graph, j.workspace, grant, pin) != nil || d.Revision.Seq != seq+1 {
			return 0, ErrLogicalJournal
		}
		seq = d.Revision.Seq
	}
	if e = rows.Err(); e != nil || seq >= maxEvents {
		return 0, ErrLogicalJournal
	}
	return seq + 1, nil
}

// Package skinstate stores the state an app skin keeps for a person (its
// windows, layout, …) and tells every open device of that person when it
// changes.
//
// One row per (user, skin key). Writes are compare-and-set on a revision so
// two devices cannot silently overwrite each other; each accepted write is
// published to the person's subscribers (in-process, keyed by user and skin).
package skinstate

import (
	"context"
	"errors"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/yogasw/wick/internal/entity"
)

// ErrConflict means the caller's base revision is not the stored one. The
// returned State carries what is stored now.
var ErrConflict = errors.New("skinstate: revision conflict")

// State is one stored snapshot. Data is a JSON object, kept verbatim.
type State struct {
	Rev  int64
	Data string
}

// Event is what a subscriber receives on every accepted write.
type Event struct {
	Rev    int64
	Data   string
	Client string
}

// Store reads and writes skin state and fans changes out to subscribers.
type Store struct {
	db *gorm.DB

	mu   sync.Mutex
	subs map[hubKey]map[chan Event]struct{}
}

type hubKey struct{ user, skin string }

// NewStore builds a Store over db (the SkinState table must be migrated).
func NewStore(db *gorm.DB) *Store {
	return &Store{db: db, subs: map[hubKey]map[chan Event]struct{}{}}
}

const emptyObject = "{}"

// Get returns the stored state; revision 0 and an empty object when the
// person has none yet.
func (s *Store) Get(ctx context.Context, user, skin string) (State, error) {
	return read(s.db.WithContext(ctx), user, skin)
}

func read(db *gorm.DB, user, skin string) (State, error) {
	var row entity.SkinState
	err := db.Where("user_id = ? AND skin_key = ?", user, skin).Limit(1).Find(&row).Error
	if err != nil {
		return State{}, err
	}
	if row.UserID == "" {
		return State{Rev: 0, Data: emptyObject}, nil
	}
	return State{Rev: row.Rev, Data: row.Data}, nil
}

// Put stores data. With baseRev set it only succeeds when that is the stored
// revision (0 = nothing stored yet); otherwise it returns ErrConflict and the
// current state. Without baseRev it overwrites. The new revision is returned
// and the change is published to the person's subscribers, tagged with client.
func (s *Store) Put(ctx context.Context, user, skin string, baseRev *int64, data, client string) (State, error) {
	var out State
	conflict := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		now := time.Now()
		if baseRev != nil {
			ok, err := writeCAS(tx, user, skin, *baseRev, data, now)
			if err != nil {
				return err
			}
			if !ok {
				cur, err := read(tx, user, skin)
				if err != nil {
					return err
				}
				out, conflict = cur, true
				return nil
			}
		} else if err := writeAny(tx, user, skin, data, now); err != nil {
			return err
		}
		cur, err := read(tx, user, skin)
		out = cur
		return err
	})
	if err != nil {
		return State{}, err
	}
	if conflict {
		return out, ErrConflict
	}
	s.publish(user, skin, Event{Rev: out.Rev, Data: out.Data, Client: client})
	return out, nil
}

// writeCAS applies the write when the stored revision is base.
func writeCAS(tx *gorm.DB, user, skin string, base int64, data string, now time.Time) (bool, error) {
	if base == 0 {
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&entity.SkinState{
			UserID: user, SkinKey: skin, Rev: 1, Data: data, UpdatedAt: now,
		})
		return res.RowsAffected == 1, res.Error
	}
	res := tx.Model(&entity.SkinState{}).
		Where("user_id = ? AND skin_key = ? AND rev = ?", user, skin, base).
		Updates(map[string]any{"rev": gorm.Expr("rev + 1"), "data": data, "updated_at": now})
	return res.RowsAffected == 1, res.Error
}

// writeAny overwrites whatever is stored, bumping the revision.
func writeAny(tx *gorm.DB, user, skin, data string, now time.Time) error {
	for i := 0; i < 3; i++ {
		res := tx.Model(&entity.SkinState{}).
			Where("user_id = ? AND skin_key = ?", user, skin).
			Updates(map[string]any{"rev": gorm.Expr("rev + 1"), "data": data, "updated_at": now})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 1 {
			return nil
		}
		ins := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&entity.SkinState{
			UserID: user, SkinKey: skin, Rev: 1, Data: data, UpdatedAt: now,
		})
		if ins.Error != nil {
			return ins.Error
		}
		if ins.RowsAffected == 1 {
			return nil
		}
		// Another writer created the row between our update and insert.
	}
	return errors.New("skinstate: could not write state")
}

// Subscribe returns a channel of changes for (user, skin) and a cancel func.
// The channel holds at most the latest undelivered event: every event carries
// the full state, so a slow reader only ever misses superseded ones.
func (s *Store) Subscribe(user, skin string) (<-chan Event, func()) {
	ch := make(chan Event, 1)
	k := hubKey{user, skin}
	s.mu.Lock()
	if s.subs[k] == nil {
		s.subs[k] = map[chan Event]struct{}{}
	}
	s.subs[k][ch] = struct{}{}
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if set := s.subs[k]; set != nil {
			delete(set, ch)
			if len(set) == 0 {
				delete(s.subs, k)
			}
		}
	}
}

func (s *Store) publish(user, skin string, ev Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.subs[hubKey{user, skin}] {
		for {
			select {
			case ch <- ev:
			default:
				// Full: drop the stale event and retry with the newer one.
				select {
				case <-ch:
				default:
				}
				continue
			}
			break
		}
	}
}

// Command secure_exchange provides account-bound transfers and explicit bearer shares.
package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
)

const maxBytes = 50_000_000
const base = "/exchange"

var durations = map[string]time.Duration{
	"10m": 10 * time.Minute, "1h": time.Hour, "1d": 24 * time.Hour,
	"7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour,
}

type cryptor interface {
	EncryptMaster(string) (string, error)
	DecryptMaster(string) (string, error)
}

// Service uses a private plugin database shared by the connector and web modes.
type Service struct {
	attempts map[string]int
	db       *gorm.DB
	crypt    cryptor
	slots    chan struct{}
	mu       sync.Mutex
}

// New builds a transfer service.
func New(db *gorm.DB, crypt cryptor) *Service {
	return &Service{db: db, crypt: crypt, slots: make(chan struct{}, 3)}
}

// Receipt contains only non-secret information safe to return to MCP.
type Receipt struct {
	ID        string    `json:"id"`
	Direction string    `json:"direction"`
	Expires   time.Time `json:"expires"`
	Ready     bool      `json:"ready"`
	Once      bool      `json:"once"`
	Link      string    `json:"link"`
}

type keys struct {
	ID, Write, Read, Share, Password, Name string
}

func random() string {
	var b [32]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func matches(a, b string) bool {
	return b != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func (k keys) cipher() (cipher.AEAD, error) {
	key, err := hex.DecodeString(k.Read)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(b)
}

func (s *Service) seal(k keys) (string, error) {
	data, err := json.Marshal(k)
	if err != nil {
		return "", err
	}
	return s.crypt.EncryptMaster(string(data))
}

func receipt(p Exchange, origin string) Receipt {
	root := strings.TrimRight(origin, "/")
	if !strings.HasSuffix(root, mount) {
		root += base
	}
	return receiptAt(p, root)
}

func receiptAt(p Exchange, root string) Receipt {
	return Receipt{p.ID, p.Direction, p.Expires, p.Ready, p.Once, root + "/#" + p.ID}
}

func (s *Service) create(ctx context.Context, owner, dir, ttl string, repeat bool) (Exchange, error) {
	if ttl == "" {
		ttl = "10m"
	}
	d, ok := durations[ttl]
	if owner == "" || !ok || (dir != "to_browser" && dir != "to_shell" && dir != "share") {
		return Exchange{}, errors.New("invalid transfer options")
	}
	k := keys{ID: random(), Write: random(), Read: random()}
	if dir == "share" {
		k.Share = random()
	}
	envelope, err := s.seal(k)
	if err != nil {
		return Exchange{}, errors.New("cannot encrypt exchange")
	}
	p := Exchange{ID: k.ID, Owner: owner, Direction: dir, Expires: time.Now().UTC().Add(d), Once: !repeat, Envelope: envelope}
	s.mu.Lock()
	defer s.mu.Unlock()
	db := s.db.WithContext(ctx)
	var count int64
	if db.Model(&Exchange{}).Where("owner = ? AND expires > ?", owner, time.Now().UTC()).Count(&count).Error != nil || count >= 16 {
		return Exchange{}, errors.New("transfer limit reached or storage unavailable")
	}
	if db.Create(&p).Error != nil {
		return Exchange{}, errors.New("cannot create transfer")
	}
	return p, nil
}

func (s *Service) find(ctx context.Context, id, owner, share string) (Exchange, keys, bool) {
	var p Exchange
	var k keys
	if len(id) != 64 || s.db.WithContext(ctx).Omit("payload").Where("id = ? AND expires > ?", id, time.Now().UTC()).Take(&p).Error != nil {
		return p, k, false
	}
	raw, err := s.crypt.DecryptMaster(p.Envelope)
	if err != nil || json.Unmarshal([]byte(raw), &k) != nil || k.ID != p.ID {
		return p, k, false
	}
	if share != "" {
		return p, k, p.Direction == "share" && p.Ready && matches(share, k.Share)
	}
	return p, k, owner != "" && p.Owner == owner
}

// Control never returns a read/write capability. Only browser and terminal
// endpoints may request a key after proving identity independently.
func (s *Service) Control(ctx context.Context, owner, origin string, args map[string]any) (Receipt, error) {
	op, _ := args["action"].(string)
	if op == "create" {
		dir, _ := args["direction"].(string)
		ttl, _ := args["ttl"].(string)
		repeat, _ := args["repeat"].(bool)
		p, err := s.create(ctx, owner, dir, ttl, repeat)
		if err != nil {
			return Receipt{}, err
		}
		return receipt(p, origin), nil
	}
	id, _ := args["id"].(string)
	if p, _, ok := s.find(ctx, id, owner, ""); ok && op == "status" {
		return receipt(p, origin), nil
	}
	return Receipt{}, errors.New("transfer unavailable")
}

// Sweep physically removes expired rows. Every access also checks expiry.
func (s *Service) Sweep(ctx context.Context) error {
	return s.db.WithContext(ctx).Where("expires <= ?", time.Now().UTC()).Delete(&Exchange{}).Error
}

// Limit costly bcrypt checks per valid share. Invalid links never allocate
// buckets. The limit is process-local, so deployments should also rate-limit
// public traffic at the ingress.
func (s *Service) allowAttempt(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.attempts == nil {
		s.attempts = make(map[string]int)
		time.AfterFunc(time.Minute, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.attempts = nil
		})
	}
	if s.attempts[id] >= 5 {
		return false
	}
	s.attempts[id]++
	return true
}

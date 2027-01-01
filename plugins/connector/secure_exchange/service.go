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

	"golang.org/x/crypto/bcrypt"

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
	notifyReady func(string)
	attempts    map[string]int
	db          *gorm.DB
	crypt       cryptor
	slots       chan struct{}
	mu          sync.Mutex
}

// New builds a transfer service.
func New(db *gorm.DB, crypt cryptor) *Service {
	return &Service{db: db, crypt: crypt, slots: make(chan struct{}, 3)}
}

// Receipt includes a narrowly scoped grant on create only. Status never
// reissues credentials.
type Receipt struct {
	ID           string         `json:"id"`
	Direction    string         `json:"direction"`
	Expires      time.Time      `json:"expires"`
	Ready        bool           `json:"ready"`
	Once         bool           `json:"once"`
	Link         string         `json:"link"`
	Transfer     *transferGrant `json:"transfer,omitempty"`
	WakeOn       string         `json:"wake_on,omitempty"`
	Mode         string         `json:"mode,omitempty"`
	OutputFormat string         `json:"output_format,omitempty"`
}

type transferGrant struct {
	URL            string                `json:"url"`
	Action         string                `json:"action"`
	Key            string                `json:"key"`
	PasswordMode   string                `json:"password_mode,omitempty"`
	ReadPassword   string                `json:"read_password,omitempty"`
	MaxUploadBytes int                   `json:"max_upload_bytes,omitempty"`
	Request        *transferInstructions `json:"request,omitempty"`
}

type keys struct {
	TerminalWrite                          bool
	TerminalRead                           string
	CustomPassword                         bool
	ID, Write, Read, Share, Password, Name string
	Structured                             *structuredTemplate `json:",omitempty"`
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

// withStructured reports only the mode and output format on control receipts.
func (r Receipt) withStructured(spec *structuredTemplate) Receipt {
	if spec != nil {
		r.Mode = spec.Mode
		r.OutputFormat = spec.Format
	}
	return r
}

func receiptAt(p Exchange, root string) Receipt {
	return Receipt{ID: p.ID, Direction: p.Direction, Expires: p.Expires, Ready: p.Ready, Once: p.Once, Link: root + "/#" + p.ID, WakeOn: key + ":" + readyTopic(p.ID)}
}

func (s *Service) create(ctx context.Context, owner, dir, ttl string, repeat bool) (Exchange, error) {
	return s.createWithGrant(ctx, owner, dir, ttl, repeat, nil, "", nil)
}

func (s *Service) createWithGrant(ctx context.Context, owner, dir, ttl string, repeat bool, grant *transferGrant, mode string, spec *structuredTemplate) (Exchange, error) {
	if ttl == "" {
		ttl = "10m"
	}
	d, ok := durations[ttl]
	if owner == "" || !ok || (dir != "to_browser" && dir != "to_shell" && dir != "share") {
		return Exchange{}, errors.New("invalid transfer options")
	}
	k := keys{ID: random(), Write: random(), Read: random(), Structured: spec}
	if dir == "share" || grant != nil && dir == "to_browser" {
		k.Share = random()
	}
	if grant != nil {
		switch dir {
		case "to_browser":
			grant.Action = "send"
			k.TerminalWrite = true
			grant.Key = k.Write
			grant.PasswordMode = mode
			grant.MaxUploadBytes = 64 << 10
			switch mode {
			case "generated":
				pass := random()[:32]
				hash, err := bcrypt.GenerateFromPassword([]byte(pass), 12)
				if err != nil {
					return Exchange{}, errors.New("cannot protect exchange")
				}
				k.Password = string(hash)
				grant.ReadPassword = pass
			case "custom":
				k.CustomPassword = true
			default:
				return Exchange{}, errors.New("password_mode must be generated or custom")
			}
		case "to_shell":
			k.TerminalRead = random()
			grant.Action = "take"
			grant.Key = k.TerminalRead
		}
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
	p, k, ok := s.load(ctx, id)
	if !ok {
		return p, k, false
	}
	if share != "" {
		return p, k, p.Ready && (p.Direction == "share" || p.Direction == "to_browser") && matches(share, k.Share)
	}
	return p, k, owner != "" && p.Owner == owner
}

func (s *Service) load(ctx context.Context, id string) (Exchange, keys, bool) {
	var p Exchange
	var k keys
	if len(id) != 64 || s.db.WithContext(ctx).Omit("payload").Where("id = ? AND expires > ?", id, time.Now().UTC()).Take(&p).Error != nil {
		return p, k, false
	}
	raw, err := s.crypt.DecryptMaster(p.Envelope)
	if err != nil || json.Unmarshal([]byte(raw), &k) != nil || k.ID != p.ID {
		return p, k, false
	}
	return p, k, true
}

// Control issues terminal capabilities only when the authenticated caller creates a transfer.
func (s *Service) Control(ctx context.Context, owner, origin string, args map[string]any) (Receipt, error) {
	op, _ := args["action"].(string)
	if op == "create" {
		dir, _ := args["direction"].(string)
		ttl, _ := args["ttl"].(string)
		repeat, _ := args["repeat"].(bool)
		var grant *transferGrant
		mode, _ := args["password_mode"].(string)
		if mode == "" {
			mode = "generated"
		}
		if dir == "to_browser" || dir == "to_shell" {
			grant = &transferGrant{}
		}
		inputMode, _ := args["mode"].(string)
		format, _ := args["output_format"].(string)
		templateText, _ := args["template"].(string)
		fieldsJSON, _ := args["fields_json"].(string)
		spec, err := parseStructured(dir, inputMode, format, templateText, fieldsJSON)
		if err != nil {
			return Receipt{}, err
		}
		p, err := s.createWithGrant(ctx, owner, dir, ttl, repeat, grant, mode, spec)
		if err != nil {
			return Receipt{}, err
		}
		result := receipt(p, origin).withStructured(spec)
		if grant != nil {
			root, _, _ := strings.Cut(result.Link, "/#")
			grant.URL = root + "/public"
			describeGrant(p.ID, grant)
			result.Transfer = grant
			if dir == "to_browser" {
				_, k, ok := s.load(ctx, p.ID)
				if !ok {
					return Receipt{}, errors.New("cannot prepare read link")
				}
				result.Link = root + "/open#" + p.ID + "." + k.Share
			}
		}
		return result, nil
	}
	id, _ := args["id"].(string)
	if op == "grant_receive" {
		return s.grantReceive(ctx, owner, origin, id)
	}
	if p, k, ok := s.find(ctx, id, owner, ""); ok && op == "status" {
		return receipt(p, origin).withStructured(k.Structured), nil
	}
	return Receipt{}, errors.New("transfer unavailable")
}

// grantReceive also supports exchanges created in the web UI, whose creation
// response intentionally does not include a terminal key.
func (s *Service) grantReceive(ctx context.Context, owner, origin, id string) (Receipt, error) {
	p, k, ok := s.find(ctx, id, owner, "")
	if !ok || p.Direction != "to_shell" || !p.Ready {
		return Receipt{}, errors.New("incoming transfer unavailable")
	}
	k.TerminalRead = random()
	envelope, err := s.seal(k)
	if err != nil {
		return Receipt{}, errors.New("cannot authorize transfer")
	}
	updated := s.db.WithContext(ctx).Model(&Exchange{}).
		Where("id = ? AND owner = ? AND envelope = ? AND expires > ?", id, owner, p.Envelope, time.Now().UTC()).
		Update("envelope", envelope)
	if updated.Error != nil || updated.RowsAffected != 1 {
		return Receipt{}, errors.New("transfer changed; check status and try again")
	}
	rec := receipt(p, origin).withStructured(k.Structured)
	root, _, _ := strings.Cut(rec.Link, "/#")
	rec.Transfer = &transferGrant{URL: root + "/public", Action: "take", Key: k.TerminalRead}
	describeGrant(p.ID, rec.Transfer)
	return rec, nil
}

// grantUpload authorizes the awaiting owner to receive an API upload while
// retaining the account-protected read path.
func (s *Service) grantUpload(ctx context.Context, owner, root, id string) (Receipt, error) {
	p, k, ok := s.find(ctx, id, owner, "")
	if !ok || p.Direction != "to_browser" || p.Ready {
		return Receipt{}, errors.New("waiting transfer unavailable")
	}
	k.Write = random()
	k.TerminalWrite = true
	envelope, err := s.seal(k)
	if err != nil {
		return Receipt{}, errors.New("cannot authorize transfer")
	}
	result := s.db.WithContext(ctx).Model(&Exchange{}).
		Where("id = ? AND owner = ? AND envelope = ? AND ready = ? AND expires > ?", id, owner, p.Envelope, false, time.Now().UTC()).
		Update("envelope", envelope)
	if result.Error != nil || result.RowsAffected != 1 {
		return Receipt{}, errors.New("transfer changed; check status and try again")
	}
	rec := receiptAt(p, root)
	rec.Transfer = &transferGrant{URL: root + "/public", Action: "send", Key: k.Write, MaxUploadBytes: 64 << 10}
	if k.CustomPassword {
		rec.Transfer.PasswordMode = "custom"
	}
	describeGrant(p.ID, rec.Transfer)
	return rec, nil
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

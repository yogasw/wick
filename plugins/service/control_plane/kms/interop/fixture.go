package main

import (
	"bytes"
	"context"
	"crypto/hpke"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	tinkpb "github.com/tink-crypto/tink-go/v2/proto/tink_go_proto"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
	"google.golang.org/protobuf/proto"
	_ "modernc.org/sqlite"
	"os"
	"path/filepath"
)

const core = "wick/deployment-key/v1"
const exchange = "wick/secure-exchange/deployment-key/v1"

type item struct {
	Context string
	Blob    string
	Payload string
}
type fixture struct {
	Secret      string
	Public      string
	OtherSecret string
	OtherPublic string
	Bundles     []item
	R2          *r2Vector
}

// Synthetic ciphertext-only KMS migration of the CURRENT production Tink
// snapshot key format. The original source private key is never in this vector.
type r2Vector struct {
	KMScope       snapshotstream.ChunkKeyScope
	TargetScope   snapshotstream.ChunkKeyScope
	Original      snapshotstream.Scope
	SourceWire    string
	KMSInfo       string
	TargetInfo    string
	KeysetWire    string
	SourceScope   snapshotstream.ChunkKeyScope
	RecipientWire string
	Ciphertext    string
	PlainDigest   string
}

func fingerprint(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func createR2Vector(kms, target hpke.PublicKey) *r2Vector {
	dir, err := os.MkdirTemp("", "wick-rkms-reuse-")
	check(err)
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "fixture.sqlite")
	db, err := sql.Open("sqlite", path)
	check(err)
	_, err = db.Exec("CREATE TABLE fixture(id INTEGER PRIMARY KEY, value TEXT NOT NULL); INSERT INTO fixture VALUES (1,'R2 offline recovery fixture')")
	check(err)
	check(db.Close())
	plain, err := os.ReadFile(path)
	check(err)
	defer clear(plain)
	h, err := snapshotstream.NewKeyset()
	check(err)
	source, err := hpke.MLKEM768X25519().GenerateKey()
	check(err)
	sourceScope := snapshotstream.ChunkKeyScope{Workspace: "lab", Dataset: "all", Sender: "source", Receiver: "source", KeyID: "snapshot-key", KeyEpoch: 1, RecoveryFingerprint: fingerprint(source.PublicKey().Bytes())}
	envelope, err := snapshotstream.WrapChunkKeyForRecipient(sourceScope, source.PublicKey().Bytes(), h)
	check(err)
	// Migration while source is reachable: existing keyset API, no new
	// key generation and no backup ciphertext rewrite.
	same, err := snapshotstream.OpenChunkKeyForRecipient(sourceScope, envelope, source)
	check(err)
	kmsScope := sourceScope
	kmsScope.Receiver = "workspace-recovery"
	kmsScope.RecoveryFingerprint = fingerprint(kms.Bytes())
	escrow, err := snapshotstream.WrapChunkKeyForRecipient(kmsScope, kms.Bytes(), same)
	check(err)
	var encrypted tinkpb.EncryptedKeyset
	check(proto.Unmarshal(escrow, &encrypted))
	targetScope := sourceScope
	targetScope.Receiver = "recipient"
	targetScope.RecoveryFingerprint = fingerprint(target.Bytes())
	original := snapshotstream.Scope{Workspace: "lab", Dataset: "all", Sender: "source", Receiver: "source", KeyID: "snapshot-key", SnapshotID: "fixture", PlainBytes: int64(len(plain))}
	codec, err := snapshotstream.New(h, int64(len(plain)))
	check(err)
	var cipher bytes.Buffer
	check(codec.Seal(context.Background(), &cipher, bytes.NewReader(plain), original))
	kmsInfo, err := snapshotstream.RecoveryEnvelopeHPKEInfo(kmsScope)
	check(err)
	targetInfo, err := snapshotstream.RecoveryEnvelopeHPKEInfo(targetScope)
	check(err)
	return &r2Vector{KMSInfo: encode(kmsInfo), TargetInfo: encode(targetInfo), KMScope: kmsScope, TargetScope: targetScope, Original: original, SourceScope: sourceScope, SourceWire: encode(envelope), KeysetWire: encode(escrow), Ciphertext: encode(cipher.Bytes()), PlainDigest: fingerprint(plain)}
}
func verifyR2(v *r2Vector, kms, target hpke.PrivateKey) {
	if v == nil {
		panic("missing R2 fixture")
	}
	raw := decode(v.RecipientWire)
	var encrypted, original tinkpb.EncryptedKeyset
	check(proto.Unmarshal(raw, &encrypted))
	check(proto.Unmarshal(decode(v.KeysetWire), &original))
	if !proto.Equal(encrypted.KeysetInfo, original.KeysetInfo) {
		panic("public Tink metadata changed")
	}
	handle, err := snapshotstream.OpenChunkKeyForRecipient(v.TargetScope, raw, target)
	check(err)
	if _, err = snapshotstream.OpenChunkKeyForRecipient(v.TargetScope, raw, kms); err == nil {
		panic("KMS itself accepted target envelope")
	}
	codec, err := snapshotstream.New(handle, v.Original.PlainBytes)
	check(err)
	d, err := os.MkdirTemp("", "wick-rkms-restore-")
	check(err)
	defer os.RemoveAll(d)
	path, err := codec.DecodeToStaging(context.Background(), d, bytes.NewReader(decode(v.Ciphertext)), v.Original)
	check(err)
	plain, err := os.ReadFile(path)
	check(err)
	if fingerprint(plain) != v.PlainDigest {
		panic("R2 ciphertext did not restore original fixture")
	}
	clear(plain)
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	check(err)
	defer db.Close()
	var value string
	check(db.QueryRow("PRAGMA quick_check").Scan(&value))
	if value != "ok" {
		panic("restored database integrity")
	}
	check(db.QueryRow("SELECT value FROM fixture WHERE id=1").Scan(&value))
	if value != "R2 offline recovery fixture" {
		panic("restored row mismatch")
	}
	wrong := v.TargetScope
	wrong.KeyEpoch++
	if _, err = snapshotstream.OpenChunkKeyForRecipient(wrong, raw, target); err == nil {
		panic("wrong epoch accepted")
	}
	rewritten := v.Original
	rewritten.Receiver = v.TargetScope.Receiver
	if _, err = codec.DecodeToStaging(context.Background(), d, bytes.NewReader(decode(v.Ciphertext)), rewritten); err == nil {
		panic("rewritten original manifest accepted")
	}
	fmt.Println("Go verified existing production snapshot keyset format, original ciphertext unchanged, source offline, SQLite exact row and integrity")
}

func check(err error) {
	if err != nil {
		panic(err)
	}
}
func decode(s string) []byte {
	raw, err := base64.StdEncoding.DecodeString(s)
	check(err)
	return raw
}
func encode(in []byte) string { return base64.StdEncoding.EncodeToString(in) }

func main() {
	kem := hpke.MLKEM768X25519()
	if len(os.Args) == 2 && os.Args[1] == "verify" {
		var f fixture
		check(json.NewDecoder(os.Stdin).Decode(&f))
		if len(f.Bundles) != 2 || f.Bundles[0].Context != core || f.Bundles[1].Context != exchange {
			panic("missing fixture context")
		}
		k, err := kem.NewPrivateKey(decode(f.Secret))
		check(err)
		invalid, err := kem.NewPrivateKey(decode(f.OtherSecret))
		check(err)
		for _, b := range f.Bundles {
			output, err := hpke.Open(invalid, hpke.HKDFSHA256(), hpke.AES256GCM(), []byte(b.Context), decode(b.Blob))
			check(err)
			expected := sha256.Sum256([]byte("wick-workerd-synthetic/v1/" + b.Context))
			if !bytes.Equal(output, expected[:]) {
				panic("payload mismatch")
			}
			wrong := core
			if wrong == b.Context {
				wrong = exchange
			}
			_, err = hpke.Open(invalid, hpke.HKDFSHA256(), hpke.AES256GCM(), []byte(wrong), decode(b.Blob))
			if err == nil {
				panic("wrong context accepted")
			}
			_, err = hpke.Open(k, hpke.HKDFSHA256(), hpke.AES256GCM(), []byte(b.Context), decode(b.Blob))
			if err == nil {
				panic("wrong recipient accepted")
			}
			mutated := decode(b.Blob)
			mutated[len(mutated)-1] ^= 1
			_, err = hpke.Open(invalid, hpke.HKDFSHA256(), hpke.AES256GCM(), []byte(b.Context), mutated)
			if err == nil {
				panic("tampered bundle accepted")
			}
		}
		verifyR2(f.R2, k, invalid)
		fmt.Printf("Go verified Worker vectors: %d; rejected wrong context, recipient, and tampering\n", len(f.Bundles))
		return
	}
	k, err := kem.GenerateKey()
	check(err)
	other, err := kem.GenerateKey()
	check(err)
	raw, err := k.Bytes()
	check(err)
	rawOther, err := other.Bytes()
	check(err)
	f := fixture{Secret: encode(raw), Public: encode(k.PublicKey().Bytes()), OtherSecret: encode(rawOther), OtherPublic: encode(other.PublicKey().Bytes()), R2: createR2Vector(k.PublicKey(), other.PublicKey())}
	for _, context := range []string{core, exchange} {
		payload := sha256.Sum256([]byte("wick-workerd-synthetic/v1/" + context))
		sealed, err := hpke.Seal(k.PublicKey(), hpke.HKDFSHA256(), hpke.AES256GCM(), []byte(context), payload[:])
		check(err)
		f.Bundles = append(f.Bundles, item{context, encode(sealed), encode(payload[:])})
	}
	check(json.NewEncoder(os.Stdout).Encode(f))
}

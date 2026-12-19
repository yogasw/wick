package main

import (
	"bytes"
	"crypto/hpke"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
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
	Bundles     []item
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
			output, err := hpke.Open(k, hpke.HKDFSHA256(), hpke.AES256GCM(), []byte(b.Context), decode(b.Blob))
			check(err)
			expected := sha256.Sum256([]byte("wick-workerd-synthetic/v1/" + b.Context))
			if !bytes.Equal(output, expected[:]) {
				panic("payload mismatch")
			}
			wrong := core
			if wrong == b.Context {
				wrong = exchange
			}
			_, err = hpke.Open(k, hpke.HKDFSHA256(), hpke.AES256GCM(), []byte(wrong), decode(b.Blob))
			if err == nil {
				panic("wrong context accepted")
			}
			_, err = hpke.Open(invalid, hpke.HKDFSHA256(), hpke.AES256GCM(), []byte(b.Context), decode(b.Blob))
			if err == nil {
				panic("wrong recipient accepted")
			}
			mutated := decode(b.Blob)
			mutated[len(mutated)-1] ^= 1
			_, err = hpke.Open(k, hpke.HKDFSHA256(), hpke.AES256GCM(), []byte(b.Context), mutated)
			if err == nil {
				panic("tampered bundle accepted")
			}
		}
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
	f := fixture{Secret: encode(raw), Public: encode(k.PublicKey().Bytes()), OtherSecret: encode(rawOther)}
	for _, context := range []string{core, exchange} {
		payload := sha256.Sum256([]byte("wick-workerd-synthetic/v1/" + context))
		sealed, err := hpke.Seal(k.PublicKey(), hpke.HKDFSHA256(), hpke.AES256GCM(), []byte(context), payload[:])
		check(err)
		f.Bundles = append(f.Bundles, item{context, encode(sealed), encode(payload[:])})
	}
	check(json.NewEncoder(os.Stdout).Encode(f))
}

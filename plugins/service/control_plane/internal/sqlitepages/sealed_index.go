package sqlitepages

import (
	"encoding/binary"
)

const indexHeader = 56

// SealCheckpointIndex protects page hashes at rest with a distinct scoped
// subkey. The caller must obtain/verify a receipt for this generation
// BEFORE atomically installing the sealed index. Never store raw hashes.
func SealCheckpointIndex(key []byte, scope DeltaScope, index PageIndex, max int64) ([]byte, error) {
	if scope.Generation != index.Generation || !validCheckpointIndex(index, max) {
		return nil, ErrInvalid
	}
	a, aad, err := scopedAEAD(key, scope, "checkpoint-index")
	if err != nil {
		return nil, err
	}
	plain := make([]byte, indexHeader+32*len(index.Hashes))
	defer clear(plain)
	binary.BigEndian.PutUint64(plain[0:8], index.Generation)
	binary.BigEndian.PutUint64(plain[8:16], uint64(index.Image.Size))
	copy(plain[16:48], index.Image.SHA[:])
	binary.BigEndian.PutUint32(plain[48:52], uint32(index.PageSize))
	binary.BigEndian.PutUint32(plain[52:56], uint32(len(index.Hashes)))
	for n, h := range index.Hashes {
		copy(plain[indexHeader+32*n:], h[:])
	}
	return a.Seal(nil, nil, plain, aad), nil
}

// OpenCheckpointIndex requires the independently verified receipt-bound
// expected image, not an image inferred from the index file itself.
func OpenCheckpointIndex(key []byte, scope DeltaScope, raw []byte, expected Image, max int64) (PageIndex, error) {
	if max < 512 || max > 512<<20 || len(raw) < indexHeader+28 || int64(len(raw)) > indexHeader+28+(max/512)*32 {
		return PageIndex{}, ErrInvalid
	}
	a, aad, err := scopedAEAD(key, scope, "checkpoint-index")
	if err != nil {
		return PageIndex{}, err
	}
	plain, err := a.Open(nil, nil, raw, aad)
	if err != nil {
		return PageIndex{}, ErrInvalid
	}
	defer clear(plain)
	if len(plain) < indexHeader {
		return PageIndex{}, ErrInvalid
	}
	count := int64(binary.BigEndian.Uint32(plain[52:56]))
	if count < 1 || int64(len(plain)) != indexHeader+32*count {
		return PageIndex{}, ErrInvalid
	}
	i := PageIndex{Generation: binary.BigEndian.Uint64(plain[0:8]), Image: Image{Size: int64(binary.BigEndian.Uint64(plain[8:16]))}, PageSize: int(binary.BigEndian.Uint32(plain[48:52])), Hashes: make([][32]byte, count)}
	copy(i.Image.SHA[:], plain[16:48])
	if scope.Generation != i.Generation || i.Image != expected || !validCheckpointIndex(i, max) {
		return PageIndex{}, ErrInvalid
	}
	for n := range i.Hashes {
		copy(i.Hashes[n][:], plain[indexHeader+32*n:])
	}
	return i, nil
}
func validCheckpointIndex(i PageIndex, max int64) bool {
	p := i.PageSize
	return i.Generation >= 1 && i.Generation <= (1<<53)-1 && max <= 512<<20 && p >= 512 && p <= 65536 && p&(p-1) == 0 && i.Image.Size >= int64(p) && i.Image.Size <= max && i.Image.Size%int64(p) == 0 && int64(len(i.Hashes)) == i.Image.Size/int64(p)
}

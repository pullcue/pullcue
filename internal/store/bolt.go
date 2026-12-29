// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"time"

	bolt "go.etcd.io/bbolt"
	bolterrors "go.etcd.io/bbolt/errors"
)

// boltBucket is the one bucket that holds every record.
var boltBucket = []byte("records")

// boltLockTimeout is how long Open waits for another process to release the
// file.
const boltLockTimeout = time.Second

// A stored value is a header followed by the record's JSON document. The
// header is the record's version as a big-endian uint64, a byte that is 1 if
// the record has an expiry, and the expiry in Unix nanoseconds as a
// big-endian int64.
const (
	boltHeaderLen = 8 + 1 + 8
	boltHasExpiry = 1
)

// Bolt is a Store in a bbolt file. Only one process can have the file open.
//
// A record's version is the bucket's sequence number at the time of the
// write, so every write in the file gets a version no record has had before.
type Bolt struct {
	db *bolt.DB
}

var _ Store = (*Bolt)(nil)

// openBolt opens or creates the bbolt file at path.
func openBolt(path string) (*Bolt, error) {
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: boltLockTimeout})
	if errors.Is(err, bolterrors.ErrTimeout) {
		return nil, fmt.Errorf("opening the store %s: another PullCue process has this file open", path)
	}
	if err != nil {
		return nil, fmt.Errorf("opening the store %s: %w", path, err)
	}
	err = db.Update(func(tx *bolt.Tx) error {
		_, err := tx.CreateBucketIfNotExists(boltBucket)
		return err
	})
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("preparing the store %s: %w", path, err)
	}
	return &Bolt{db: db}, nil
}

// Get implements Store.
func (b *Bolt) Get(_ context.Context, key string) (Record, error) {
	var r Record
	err := b.db.View(func(tx *bolt.Tx) error {
		v := tx.Bucket(boltBucket).Get([]byte(key))
		if v == nil {
			return ErrNotFound
		}
		var err error
		r, err = decodeBolt(key, v)
		return err
	})
	return r, err
}

// Put implements Store.
func (b *Bolt) Put(_ context.Context, r Record) (Version, error) {
	var version Version
	err := b.db.Update(func(tx *bolt.Tx) error {
		bk := tx.Bucket(boltBucket)
		if r.Version != "" {
			old := bk.Get([]byte(r.Key))
			if old == nil {
				return ErrConflict
			}
			oldRec, err := decodeBolt(r.Key, old)
			if err != nil {
				return err
			}
			if oldRec.Version != r.Version {
				return ErrConflict
			}
		}
		var err error
		version, err = writeBolt(bk, r)
		return err
	})
	if err != nil {
		return "", err
	}
	return version, nil
}

// Create implements Store.
func (b *Bolt) Create(_ context.Context, r Record) (Version, error) {
	var version Version
	err := b.db.Update(func(tx *bolt.Tx) error {
		bk := tx.Bucket(boltBucket)
		if bk.Get([]byte(r.Key)) != nil {
			return ErrExists
		}
		var err error
		version, err = writeBolt(bk, r)
		return err
	})
	if err != nil {
		return "", err
	}
	return version, nil
}

// Delete implements Store.
func (b *Bolt) Delete(_ context.Context, key string) error {
	return b.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(boltBucket).Delete([]byte(key))
	})
}

// List implements Store.
func (b *Bolt) List(_ context.Context, prefix string) ([]Record, error) {
	var out []Record
	err := b.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket(boltBucket).Cursor()
		p := []byte(prefix)
		for k, v := c.Seek(p); k != nil && bytes.HasPrefix(k, p); k, v = c.Next() {
			r, err := decodeBolt(string(k), v)
			if err != nil {
				return err
			}
			out = append(out, r)
		}
		return nil
	})
	return out, err
}

// Close implements Store.
func (b *Bolt) Close() error { return b.db.Close() }

// writeBolt stores r in bk with the bucket's next sequence number as its
// version, and returns the version.
func writeBolt(bk *bolt.Bucket, r Record) (Version, error) {
	seq, err := bk.NextSequence()
	if err != nil {
		return "", err
	}
	v := make([]byte, boltHeaderLen, boltHeaderLen+len(r.Value))
	binary.BigEndian.PutUint64(v[0:8], seq)
	if exp := normalExpiry(r.Expires); !exp.IsZero() {
		v[8] = boltHasExpiry
		binary.BigEndian.PutUint64(v[9:17], uint64(exp.UnixNano()))
	}
	v = append(v, r.Value...)
	if err := bk.Put([]byte(r.Key), v); err != nil {
		return "", err
	}
	return boltVersion(seq), nil
}

// decodeBolt reads a stored value. It copies the document, because bbolt's
// memory is valid only inside the transaction.
func decodeBolt(key string, v []byte) (Record, error) {
	if len(v) < boltHeaderLen {
		return Record{}, fmt.Errorf("the stored record %q is damaged", key)
	}
	r := Record{
		Key:     key,
		Value:   bytes.Clone(v[boltHeaderLen:]),
		Version: boltVersion(binary.BigEndian.Uint64(v[0:8])),
	}
	if v[8] == boltHasExpiry {
		r.Expires = time.Unix(0, int64(binary.BigEndian.Uint64(v[9:17]))).UTC()
	}
	return r, nil
}

func boltVersion(seq uint64) Version {
	return Version(strconv.FormatUint(seq, 10))
}

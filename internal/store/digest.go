package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"fmt"
)

// SchemaSHA256 identifies the market.db schema this package applies, so a
// pinned comparison can say which table shapes its input was read through.
func SchemaSHA256() string {
	sum := sha256.Sum256([]byte(schema))
	return hex.EncodeToString(sum[:])
}

// Digest identifies the five_minute rows at or before a bound: their count,
// the first and last timestamps among them, how many five-minute timestamps
// over that span have any row against how many the span has, and a SHA-256
// of every row's values. FirstTS and LastTS are nil when no row qualifies.
type Digest struct {
	SHA256          string `json:"sha256"`
	Rows            int64  `json:"rows"`
	FirstTS         *int64 `json:"first_ts"`
	LastTS          *int64 `json:"last_ts"`
	Windows         int64  `json:"windows"`
	ExpectedWindows int64  `json:"expected_windows"`
}

// DigestFiveMinute hashes every five_minute row stamped at or before
// throughTS, in the table's clustered (ts, item_id) order. Each row
// contributes its ts, item ID, both prices and both volumes as big-endian
// 64-bit values, a missing price as a distinct marker rather than zero, so
// two stores hash alike only when every row a replay bounded there could
// read is identical. Rows after throughTS are not read, so collecting more
// data later leaves the digest unchanged.
func (s *Store) DigestFiveMinute(throughTS int64) (Digest, error) {
	rows, err := s.db.Query(
		`SELECT ts, item_id, avg_high_price, avg_low_price, high_price_volume, low_price_volume
		 FROM five_minute WHERE ts <= ? ORDER BY ts ASC, item_id ASC`, throughTS)
	if err != nil {
		return Digest{}, fmt.Errorf("store: digest five_minute: %w", err)
	}
	defer rows.Close()

	h := sha256.New()
	var buf [8]byte
	write := func(v int64) {
		binary.BigEndian.PutUint64(buf[:], uint64(v))
		_, _ = h.Write(buf[:])
	}
	writePrice := func(v sql.NullInt64) {
		if !v.Valid {
			_, _ = h.Write([]byte{0})
			return
		}
		_, _ = h.Write([]byte{1})
		write(v.Int64)
	}
	var d Digest
	var first, last int64
	prevTS := int64(-1)
	for rows.Next() {
		var ts, itemID, highVol, lowVol int64
		var high, low sql.NullInt64
		if err := rows.Scan(&ts, &itemID, &high, &low, &highVol, &lowVol); err != nil {
			return Digest{}, fmt.Errorf("store: scan digest row: %w", err)
		}
		write(ts)
		write(itemID)
		writePrice(high)
		writePrice(low)
		write(highVol)
		write(lowVol)
		if d.Rows == 0 {
			first = ts
		}
		if ts != prevTS {
			d.Windows++
			prevTS = ts
		}
		last = ts
		d.Rows++
	}
	if err := rows.Err(); err != nil {
		return Digest{}, fmt.Errorf("store: digest five_minute: %w", err)
	}
	d.SHA256 = hex.EncodeToString(h.Sum(nil))
	if d.Rows > 0 {
		d.FirstTS, d.LastTS = &first, &last
		d.ExpectedWindows = (last-first)/BucketSeconds + 1
	}
	return d, nil
}

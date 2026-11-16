package config

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
)

func allocateRowID(ids []int64, random io.Reader) (int64, error) {
	var largest int64
	for _, id := range ids {
		if id > largest {
			largest = id
		}
	}
	if largest < math.MaxInt64 {
		return largest + 1, nil
	}
	// SQLite INTEGER PRIMARY KEY без AUTOINCREMENT при MaxInt64 проверяет
	// до 100 случайных кандидатов из диапазона 1..2^62.
	used := make(map[int64]bool, len(ids))
	for _, id := range ids {
		used[id] = true
	}
	for range 100 {
		var bytes [8]byte
		if _, err := io.ReadFull(random, bytes[:]); err != nil {
			return 0, err
		}
		id := int64(binary.LittleEndian.Uint64(bytes[:])&uint64(math.MaxInt64>>1)) + 1
		if !used[id] {
			return id, nil
		}
	}
	return 0, errors.New("no unused ID found after 100 attempts")
}

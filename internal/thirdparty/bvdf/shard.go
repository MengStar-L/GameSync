package bvdf

import (
	"encoding/binary"
	"errors"
	"fmt"
)

const AppInfoMagic42 = 0x0756442a

// Steam v42 splits appinfo into shards with a fixed-width directory, a
// shard-local table of NUL-terminated keys and indexed binary KV payloads.
func parseShard(data []byte) (map[uint32]string, error) {
	const header, stride, prefix = 44, 80, 20
	if len(data) < header {
		return nil, errors.New("bvdf: truncated v42 header")
	}
	field := func(offset int) uint64 { return uint64(binary.LittleEndian.Uint32(data[offset:])) }
	count, dirSize, keyCount, keySize, payloadSize := field(16), field(20), field(24), field(28), field(32)
	if count*stride != dirSize || header+dirSize+keySize+payloadSize != uint64(len(data)) || keyCount > keySize || keyCount > 1<<20 {
		return nil, errors.New("bvdf: invalid v42 sections")
	}
	keys := header + dirSize
	payload := keys + keySize
	table := make([]byte, 4+keySize)
	binary.LittleEndian.PutUint32(table, uint32(keyCount))
	copy(table[4:], data[keys:payload])
	strings, err := parseStringTable(table)
	if err != nil {
		return nil, err
	}
	types := make(map[uint32]string, count)
	for i := 0; i < int(count); i++ {
		pos := header + i*stride
		id, start, size := uint32(field(pos)), field(pos+4), field(pos+8)
		if id == 0 || size < prefix || start+size > payloadSize {
			return nil, errors.New("bvdf: invalid v42 entry")
		}
		parser := binaryKVParser{data: data[payload+start+prefix : payload+start+size], stringTable: strings}
		kind, err := parser.parseAppType()
		if err != nil {
			return nil, fmt.Errorf("bvdf: app %d: %w", id, err)
		}
		types[id] = kind
	}
	return types, nil
}

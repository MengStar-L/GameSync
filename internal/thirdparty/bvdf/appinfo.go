// Copyright (c) 2026 Lemon4ksan All rights reserved.
// Use of this source code is governed by a BSD-style license. See
// THIRD_PARTY_NOTICES.md in the repository root.

// Package bvdf contains the narrow Valve Binary KeyValues parser needed for
// Steam's appinfo.vdf file. It intentionally exposes only application types.
package bvdf

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
)

const (
	AppInfoMagic40 = 0x07564428
	AppInfoMagic41 = 0x07564429
)

const (
	kvTypeObject     = uint8(0)
	kvTypeString     = uint8(1)
	kvTypeInt32      = uint8(2)
	kvTypeFloat32    = uint8(3)
	kvTypePointer    = uint8(4)
	kvTypeWideString = uint8(5)
	kvTypeColor      = uint8(6)
	kvTypeUint64     = uint8(7)
	kvTypeEnd        = uint8(8)
	kvTypeEndAlt     = uint8(11)
	kvTypeInt64      = uint8(13)

	maxObjectDepth = 64
)

// ParseAppTypes returns each app ID's common.type value. Unknown or missing
// types are represented by an empty string.
func ParseAppTypes(data []byte) (map[uint32]string, error) {
	if len(data) < 8 {
		return nil, errors.New("bvdf: appinfo header too short")
	}

	magic := binary.LittleEndian.Uint32(data[:4])
	appsStart := 8
	appsEnd := len(data)
	var stringTable []string

	switch magic {
	case AppInfoMagic42:
		return parseShard(data)
	case AppInfoMagic40:
	case AppInfoMagic41:
		if len(data) < 16 {
			return nil, errors.New("bvdf: appinfo v41 header too short")
		}
		tableOffset := binary.LittleEndian.Uint64(data[8:16])
		if tableOffset < 16 || tableOffset > uint64(len(data)) {
			return nil, errors.New("bvdf: invalid appinfo string table offset")
		}
		appsStart = 16
		appsEnd = int(tableOffset)
		var err error
		stringTable, err = parseStringTable(data[appsEnd:])
		if err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("bvdf: unsupported appinfo magic 0x%x", magic)
	}

	types := make(map[uint32]string)
	for offset := appsStart; ; {
		if offset+4 > appsEnd {
			return nil, errors.New("bvdf: appinfo entry terminator is missing")
		}
		appID := binary.LittleEndian.Uint32(data[offset : offset+4])
		if appID == 0 {
			break
		}
		if offset+68 > appsEnd {
			return nil, errors.New("bvdf: unexpected EOF reading app entry header")
		}

		size := binary.LittleEndian.Uint32(data[offset+4 : offset+8])
		if size < 60 {
			return nil, fmt.Errorf("bvdf: invalid app entry size %d", size)
		}
		payloadStart := offset + 68
		payloadSize := uint64(size - 60)
		payloadEnd64 := uint64(payloadStart) + payloadSize
		if payloadEnd64 > uint64(appsEnd) {
			return nil, errors.New("bvdf: unexpected EOF reading app entry payload")
		}
		payloadEnd := int(payloadEnd64)

		parser := binaryKVParser{data: data[payloadStart:payloadEnd], stringTable: stringTable}
		appType, err := parser.parseAppType()
		if err != nil {
			return nil, fmt.Errorf("bvdf: app %d: %w", appID, err)
		}
		types[appID] = appType
		offset = payloadEnd
	}

	return types, nil
}

func parseStringTable(data []byte) ([]string, error) {
	if len(data) < 4 {
		return nil, errors.New("bvdf: string table too short")
	}
	count := binary.LittleEndian.Uint32(data[:4])
	if uint64(count) > uint64(len(data)-4) {
		return nil, errors.New("bvdf: invalid string table count")
	}

	values := make([]string, 0, int(count))
	offset := 4
	for range count {
		end := bytes.IndexByte(data[offset:], 0)
		if end < 0 {
			return nil, errors.New("bvdf: unterminated string table value")
		}
		values = append(values, string(data[offset:offset+end]))
		offset += end + 1
	}
	return values, nil
}

type binaryKVParser struct {
	data        []byte
	offset      int
	stringTable []string
	appType     string
}

func (p *binaryKVParser) parseAppType() (string, error) {
	if err := p.parseObject(nil, 0); err != nil {
		return "", err
	}
	return p.appType, nil
}

func (p *binaryKVParser) parseObject(path []string, depth int) error {
	if depth > maxObjectDepth {
		return errors.New("object nesting is too deep")
	}
	for {
		kvType, err := p.readByte()
		if err != nil {
			return errors.New("unexpected EOF reading value type")
		}
		if kvType == kvTypeEnd || kvType == kvTypeEndAlt {
			return nil
		}

		key, err := p.readKey()
		if err != nil {
			return err
		}
		keyPath := append(path, key)
		switch kvType {
		case kvTypeObject:
			if err := p.parseObject(keyPath, depth+1); err != nil {
				return err
			}
		case kvTypeString:
			value, err := p.readCString()
			if err != nil {
				return err
			}
			if isCommonTypePath(keyPath) {
				p.appType = value
			}
		case kvTypeWideString:
			if err := p.skipWideString(); err != nil {
				return err
			}
		case kvTypeInt32, kvTypeFloat32, kvTypePointer, kvTypeColor:
			if err := p.skip(4); err != nil {
				return err
			}
		case kvTypeUint64, kvTypeInt64:
			if err := p.skip(8); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unknown value type %d", kvType)
		}
	}
}

func isCommonTypePath(path []string) bool {
	return len(path) >= 2 &&
		strings.EqualFold(path[len(path)-2], "common") &&
		strings.EqualFold(path[len(path)-1], "type")
}

func (p *binaryKVParser) readKey() (string, error) {
	if p.stringTable == nil {
		return p.readCString()
	}
	if err := p.ensure(4); err != nil {
		return "", errors.New("unexpected EOF reading string table index")
	}
	index := binary.LittleEndian.Uint32(p.data[p.offset : p.offset+4])
	p.offset += 4
	if index >= uint32(len(p.stringTable)) {
		return "", fmt.Errorf("invalid string table index %d", index)
	}
	return p.stringTable[index], nil
}

func (p *binaryKVParser) readCString() (string, error) {
	if p.offset >= len(p.data) {
		return "", errors.New("unexpected EOF reading string")
	}
	end := bytes.IndexByte(p.data[p.offset:], 0)
	if end < 0 {
		return "", errors.New("unterminated string")
	}
	value := string(p.data[p.offset : p.offset+end])
	p.offset += end + 1
	return value, nil
}

func (p *binaryKVParser) skipWideString() error {
	for {
		if err := p.ensure(2); err != nil {
			return errors.New("unexpected EOF reading wide string")
		}
		value := binary.LittleEndian.Uint16(p.data[p.offset : p.offset+2])
		p.offset += 2
		if value == 0 {
			return nil
		}
	}
}

func (p *binaryKVParser) readByte() (byte, error) {
	if err := p.ensure(1); err != nil {
		return 0, err
	}
	value := p.data[p.offset]
	p.offset++
	return value, nil
}

func (p *binaryKVParser) skip(count int) error {
	if err := p.ensure(count); err != nil {
		return errors.New("unexpected EOF reading scalar value")
	}
	p.offset += count
	return nil
}

func (p *binaryKVParser) ensure(count int) error {
	if count < 0 || p.offset > len(p.data)-count {
		return errors.New("unexpected EOF")
	}
	return nil
}

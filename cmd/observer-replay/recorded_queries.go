package main

import (
	"bytes"
	"encoding/binary"
	"slices"
	"sync"

	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

const (
	maxRecordedQueryEntries = 512
	maxRecordedQueryBytes   = 2 << 20
	recordedQueryMissing    = uint32(1 << 31)
)

type recordedQueryKey struct {
	opcode uint16
	id     uint64
}

// The replay sender remembers observed replies; the local viewer reader looks
// them up. One cache belongs to one authenticated synthetic world connection.
type recordedQueryCache struct {
	mu        sync.RWMutex
	responses map[recordedQueryKey][]byte
	order     []recordedQueryKey
	bytes     int
}

func (c *recordedQueryCache) remember(op uint16, body []byte) {
	if len(body) > worldconn.MaxPacketSize-2 {
		return
	}
	key := recordedResponseKey(op, body)
	if key.id == 0 {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.responses == nil {
		c.responses = make(map[recordedQueryKey][]byte)
	}
	if old, found := c.responses[key]; found {
		c.bytes -= len(old)
		at := slices.Index(c.order, key)
		c.order = slices.Delete(c.order, at, at+1)
	}
	for len(c.order) >= maxRecordedQueryEntries || c.bytes+len(body) > maxRecordedQueryBytes {
		oldest := c.order[0]
		c.order = c.order[1:]
		c.bytes -= len(c.responses[oldest])
		delete(c.responses, oldest)
	}
	c.responses[key] = bytes.Clone(body)
	c.order = append(c.order, key)
	c.bytes += len(body)
}

func (c *recordedQueryCache) lookup(request uint32, body []byte) (op uint16, response []byte, ok bool) {
	key := recordedRequestKey(request, body)
	if key.id == 0 {
		return 0, nil, false
	}
	c.mu.RLock()
	stored, found := c.responses[key]
	c.mu.RUnlock()
	if !found {
		return 0, nil, false
	}
	// Stored slices are immutable; eviction and replacement cannot affect this
	// reference after releasing the read lock.
	return key.opcode, bytes.Clone(stored), true
}

func recordedRequestKey(op uint32, body []byte) recordedQueryKey {
	if op == opcode.CMSGNameQuery {
		if len(body) != 8 {
			return recordedQueryKey{}
		}
		return recordedQueryKey{opcode.SMSGNameQueryResponse, binary.LittleEndian.Uint64(body)}
	}

	var response uint16
	var size int
	switch op {
	case opcode.CMSGItemQuerySingle:
		response, size = opcode.SMSGItemQuerySingleResponse, 4
	case opcode.CMSGCreatureQuery:
		response, size = opcode.SMSGCreatureQueryResponse, 12
	case opcode.CMSGPetNameQuery:
		response, size = opcode.SMSGPetNameQueryResponse, 12
	case opcode.CMSGGameobjectQuery:
		response, size = opcode.SMSGGameobjectQueryResponse, 12
	default:
		return recordedQueryKey{}
	}
	if len(body) != size {
		return recordedQueryKey{}
	}
	// Creature and gameobject queries carry an instance GUID, but the recorded
	// reply is a static template identified by entry alone.
	entry := binary.LittleEndian.Uint32(body)
	if entry&recordedQueryMissing != 0 {
		return recordedQueryKey{}
	}
	return recordedQueryKey{response, uint64(entry)}
}

func recordedResponseKey(op uint16, body []byte) recordedQueryKey {
	switch op {
	case opcode.SMSGNameQueryResponse:
		return recordedQueryKey{op, recordedNameGUID(body)}
	case opcode.SMSGItemQuerySingleResponse, opcode.SMSGCreatureQueryResponse, opcode.SMSGGameobjectQueryResponse:
		if len(body) < 4 {
			return recordedQueryKey{}
		}
		entry := binary.LittleEndian.Uint32(body)
		// A recorded negative reply is one flagged entry word. Retain the
		// flag in its payload and use the unflagged entry only for matching.
		if (entry&recordedQueryMissing != 0) != (len(body) == 4) {
			return recordedQueryKey{}
		}
		return recordedQueryKey{op, uint64(entry &^ recordedQueryMissing)}
	case opcode.SMSGPetNameQueryResponse:
		if len(body) < 10 {
			return recordedQueryKey{}
		}
		return recordedQueryKey{op, uint64(binary.LittleEndian.Uint32(body))} // The pet's number.
	default:
		return recordedQueryKey{}
	}
}

func recordedNameGUID(body []byte) uint64 {
	if len(body) < 2 {
		return 0
	}
	mask, rest := body[0], body[1:]
	var guid uint64
	for octet := range 8 {
		if mask&(1<<octet) == 0 {
			continue
		}
		if len(rest) == 0 || rest[0] == 0 {
			return 0
		}
		guid |= uint64(rest[0]) << (octet * 8)
		rest = rest[1:]
	}
	if len(rest) == 0 {
		return 0
	}
	if rest[0] == 1 && len(rest) == 1 {
		return guid // Well-formed recorded name-not-found reply.
	}
	if rest[0] != 0 {
		return 0
	}
	name, rest, ok := bytes.Cut(rest[1:], []byte{0})
	if !ok || len(name) == 0 {
		return 0
	}
	_, rest, ok = bytes.Cut(rest, []byte{0}) // Realm suffix.
	if !ok || len(rest) < 4 {
		return 0
	}
	declined, rest := rest[3], rest[4:]
	switch declined {
	case 0:
	case 1:
		for range 5 {
			_, rest, ok = bytes.Cut(rest, []byte{0})
			if !ok {
				return 0
			}
		}
	default:
		return 0
	}
	if len(rest) != 0 {
		return 0
	}
	return guid
}

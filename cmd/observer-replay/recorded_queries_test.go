package main

import (
	"bytes"
	"encoding/binary"
	"sync"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func TestRecordedQueriesMatchKnownReplies(t *testing.T) {
	var cache recordedQueryCache
	const entry = 810
	const guid = 0x1700340056
	nameRequest := binary.LittleEndian.AppendUint64(nil, guid)
	nameReply := append(packedGUID(guid), "\x00Joel\x00\x00\x01\x00\x01\x00"...)
	declinedReply := append(packedGUID(guid+1), "\x00Arlen\x00\x00\x01\x00\x01\x01a\x00b\x00c\x00d\x00e\x00"...)
	cache.remember(opcode.SMSGNameQueryResponse, nameReply)
	cache.remember(opcode.SMSGNameQueryResponse, declinedReply)
	assertRecordedReply(t, &cache, opcode.CMSGNameQuery, nameRequest, opcode.SMSGNameQueryResponse, nameReply)
	assertRecordedReply(t, &cache, opcode.CMSGNameQuery, binary.LittleEndian.AppendUint64(nil, guid+1), opcode.SMSGNameQueryResponse, declinedReply)
	assertRecordedMiss(t, &cache, opcode.CMSGNameQuery, binary.LittleEndian.AppendUint64(nil, guid+(1<<48)))

	missingName := append(packedGUID(guid), 1)
	cache.remember(opcode.SMSGNameQueryResponse, missingName)
	assertRecordedReply(t, &cache, opcode.CMSGNameQuery, nameRequest, opcode.SMSGNameQueryResponse, missingName)

	for _, template := range []struct {
		request  uint32
		response uint16
		instance bool
		suffix   byte
	}{
		{opcode.CMSGItemQuerySingle, opcode.SMSGItemQuerySingleResponse, false, 1},
		{opcode.CMSGCreatureQuery, opcode.SMSGCreatureQueryResponse, true, 2},
		{opcode.CMSGGameobjectQuery, opcode.SMSGGameobjectQueryResponse, true, 3},
	} {
		request := binary.LittleEndian.AppendUint32(nil, entry)
		other := binary.LittleEndian.AppendUint32(nil, entry+1)
		if template.instance {
			request = binary.LittleEndian.AppendUint64(request, guid)
			other = binary.LittleEndian.AppendUint64(other, guid)
		}
		assertRecordedMiss(t, &cache, template.request, request)
		// The cache interprets the key word and keeps the template suffix opaque.
		positive := append(binary.LittleEndian.AppendUint32(nil, entry), template.suffix)
		cache.remember(template.response, positive)
		assertRecordedReply(t, &cache, template.request, request, template.response, positive)
		assertRecordedMiss(t, &cache, template.request, other)
		missing := binary.LittleEndian.AppendUint32(nil, entry|recordedQueryMissing)
		cache.remember(template.response, missing)
		assertRecordedReply(t, &cache, template.request, request, template.response, missing)
	}
}

func TestRecordedQueriesIgnoreMalformedKeys(t *testing.T) {
	var cache recordedQueryCache
	const guid = 0x2134
	const entry = 810
	nameRequest := binary.LittleEndian.AppendUint64(nil, guid)
	request := binary.LittleEndian.AppendUint32(nil, entry)
	cache.remember(opcode.SMSGMessagechat, append(bytes.Clone(request), 99))
	for _, body := range [][]byte{
		{3, 0x34},       // Truncated packed GUID.
		{3, 0x34, 0, 1}, // Noncanonical zero byte in a present GUID octet.
		append(packedGUID(guid), 2),
		append(packedGUID(guid), 1, 0),
		append(packedGUID(guid), "\x00Joel\x00\x00\x01\x00\x01\x01a\x00"...),
	} {
		cache.remember(opcode.SMSGNameQueryResponse, body)
	}
	assertRecordedMiss(t, &cache, opcode.CMSGNameQuery, nameRequest)

	cache.remember(opcode.SMSGItemQuerySingleResponse, request) // Missing positive suffix.
	cache.remember(opcode.SMSGItemQuerySingleResponse, append(binary.LittleEndian.AppendUint32(nil, entry|recordedQueryMissing), 1))
	cache.remember(opcode.SMSGItemQuerySingleResponse, append(make([]byte, 4), 1)) // Zero entry.
	assertRecordedMiss(t, &cache, opcode.CMSGItemQuerySingle, request)

	cache.remember(opcode.SMSGNameQueryResponse, append(packedGUID(guid), 1))
	cache.remember(opcode.SMSGItemQuerySingleResponse, binary.LittleEndian.AppendUint32(nil, entry|recordedQueryMissing))
	assertRecordedMiss(t, &cache, opcode.CMSGNameQuery, append(nameRequest, 0))
	assertRecordedMiss(t, &cache, opcode.CMSGNameQuery, nameRequest[:7])
	assertRecordedMiss(t, &cache, opcode.CMSGItemQuerySingle, append(request, 0))
	assertRecordedMiss(t, &cache, opcode.CMSGItemQuerySingle, binary.LittleEndian.AppendUint32(nil, entry|recordedQueryMissing))
	assertRecordedMiss(t, &cache, opcode.CMSGCreatureQuery, request)
	assertRecordedMiss(t, &cache, opcode.CMSGGameobjectQuery, request)
	assertRecordedMiss(t, &cache, opcode.CMSGMessagechat, request)
}

func TestRecordedQueriesOwnCopiesAndBounds(t *testing.T) {
	t.Run("entry count and replacement", func(t *testing.T) {
		var cache recordedQueryCache
		for entry := uint32(1); entry <= maxRecordedQueryEntries; entry++ {
			cache.remember(opcode.SMSGItemQuerySingleResponse, binary.LittleEndian.AppendUint32(nil, entry|recordedQueryMissing))
		}
		command := binary.LittleEndian.AppendUint32(nil, 1)
		body := append(bytes.Clone(command), 10)
		cache.remember(opcode.SMSGItemQuerySingleResponse, body)
		body[4] = 90
		_, taken, ok := cache.lookup(opcode.CMSGItemQuerySingle, command)
		if !ok || len(taken) != 5 || taken[4] != 10 {
			t.Fatalf("remember must own a copy: %v, %v", taken, ok)
		}
		taken[4] = 90
		cache.remember(opcode.SMSGItemQuerySingleResponse, binary.LittleEndian.AppendUint32(nil, (maxRecordedQueryEntries+1)|recordedQueryMissing))
		assertRecordedReply(t, &cache, opcode.CMSGItemQuerySingle, command, opcode.SMSGItemQuerySingleResponse, append(bytes.Clone(command), 10))
		assertRecordedMiss(t, &cache, opcode.CMSGItemQuerySingle, binary.LittleEndian.AppendUint32(nil, 2))
		if len(cache.responses) != maxRecordedQueryEntries {
			t.Fatalf("cached entries = %d", len(cache.responses))
		}
		var otherConnection recordedQueryCache
		assertRecordedMiss(t, &otherConnection, opcode.CMSGItemQuerySingle, command)
	})

	t.Run("payload bytes", func(t *testing.T) {
		var cache recordedQueryCache
		body := make([]byte, maxRecordedQueryBytes/4)
		for entry := uint32(1); entry <= 5; entry++ {
			binary.LittleEndian.PutUint32(body, entry)
			cache.remember(opcode.SMSGItemQuerySingleResponse, body)
		}
		assertRecordedMiss(t, &cache, opcode.CMSGItemQuerySingle, binary.LittleEndian.AppendUint32(nil, 1))
		assertRecordedReply(t, &cache, opcode.CMSGItemQuerySingle, binary.LittleEndian.AppendUint32(nil, 5), opcode.SMSGItemQuerySingleResponse, body)
		if len(cache.responses) != 4 || cache.bytes != maxRecordedQueryBytes {
			t.Fatalf("cached entries = %d, bytes = %d", len(cache.responses), cache.bytes)
		}
	})
}

func TestRecordedQueriesReadersAndWriter(t *testing.T) {
	var cache recordedQueryCache
	var workers sync.WaitGroup
	for worker := range 4 {
		workers.Go(func() {
			entry := uint32(worker) + 1
			request := binary.LittleEndian.AppendUint32(nil, entry)
			body := binary.LittleEndian.AppendUint32(nil, entry|recordedQueryMissing)
			for range 100 {
				cache.remember(opcode.SMSGItemQuerySingleResponse, body)
				_, response, ok := cache.lookup(opcode.CMSGItemQuerySingle, request)
				if !ok || !bytes.Equal(response, body) {
					t.Error("concurrent lookup lost its observed reply")
					return
				}
			}
		})
	}
	workers.Wait()
}

func assertRecordedReply(t *testing.T, cache *recordedQueryCache, request uint32, requestBody []byte, wantOpcode uint16, wantBody []byte) {
	t.Helper()
	op, body, ok := cache.lookup(request, requestBody)
	if !ok || op != wantOpcode || !bytes.Equal(body, wantBody) {
		t.Fatalf("request %#x got opcode %#x with %d bytes and ok=%v, want %#x with %d bytes", request, op, len(body), ok, wantOpcode, len(wantBody))
	}
}

func assertRecordedMiss(t *testing.T, cache *recordedQueryCache, request uint32, body []byte) {
	t.Helper()
	if op, response, ok := cache.lookup(request, body); ok || op != 0 || response != nil {
		t.Fatalf("unexpected reply to request %#x", request)
	}
}

package main

import (
	"bytes"
	"encoding/binary"
	"log"
	"sync"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// A packet can show somebody before the next sample says who it is. The client
// asks once, and without an answer it labels them "Unknown" for good. Keep the
// question and answer it as soon as the source knows.

const (
	maxOpenQuestions = 1024
	maxQuestionTries = 1200 // Five minutes of samples.
)

type openQuestion struct {
	op    uint32
	body  []byte
	tries int
}

type openQuestions struct {
	mu   sync.Mutex
	open map[recordedQueryKey]openQuestion
	pets map[uint64]livePet
	told map[uint64]petTold

	unknown map[uint32]bool // Creature kinds without a template.
}

// livePet is a minion's creature entry and, once the source knows it, its own
// name.
type livePet struct {
	GUID  uint64 `json:"guid,string"`
	Entry uint32 `json:"entry"`
	Name  string `json:"name"`
	Named uint32 `json:"named"` // UNIT_FIELD_PET_NAME_TIMESTAMP
}

// petTold is what the client was told last about a minion.
type petTold struct {
	name    string
	date    uint32
	renamed bool
}

func livePets(rows []livePet) map[uint64]livePet {
	pets := make(map[uint64]livePet, len(rows))
	for _, pet := range rows {
		if pet.GUID>>52 == 0xF14 && pet.Entry != 0 && len(pet.Name) <= 48 {
			pets[pet.GUID] = pet
		}
	}
	return pets
}

func (q *openQuestions) begin(pets map[uint64]livePet) {
	if q == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.learn(pets)
}

// learn keeps every minion a sample held, gone or not. The client asks once
// more for one that has just gone, and until that is answered it asks nothing
// about the same minion called anew, which it then calls "Unknown" for good.
func (q *openQuestions) learn(pets map[uint64]livePet) {
	if q.pets == nil {
		q.pets = make(map[uint64]livePet, len(pets))
	}
	for guid, pet := range pets {
		if pet.Name == "" {
			pet.Name = q.pets[guid].Name
		}
		q.pets[guid] = pet
	}
}

func (q *openQuestions) ask(op uint32, body []byte) {
	if q == nil {
		return
	}
	key := recordedRequestKey(op, body)
	if key.id == 0 {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.open == nil {
		q.open = make(map[recordedQueryKey]openQuestion)
	}
	if len(q.open) < maxOpenQuestions {
		q.open[key] = openQuestion{op: op, body: bytes.Clone(body)}
	}
}

func (q *openQuestions) answered(op uint16, body []byte) {
	if q == nil {
		return
	}
	key := recordedResponseKey(op, body)
	if key.id == 0 {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.open, key)
}

func (q *openQuestions) retry(world *worldWire, pets map[uint64]livePet) error {
	if q == nil {
		return nil
	}
	q.mu.Lock()
	q.learn(pets)
	var again []openQuestion
	for key, question := range q.open {
		if question.tries++; question.tries > maxQuestionTries {
			delete(q.open, key)
			continue
		}
		q.open[key] = question
		again = append(again, question)
	}
	q.mu.Unlock()
	for _, question := range again {
		if _, err := handleViewerRequest(world, question.op, question.body); err != nil {
			return err
		}
	}
	return world.namePets(pets)
}

// namePets gives minions called by their kind their own name when that comes.
// The client keeps the first name it is told for a date, so the date moves on
// by one, as when a hunter renames a pet, and the client asks again.
func (world *worldWire) namePets(pets map[uint64]livePet) error {
	q := world.questions
	for guid, shown := range pets {
		name := world.petName(guid)
		q.mu.Lock()
		told, ok := q.told[guid]
		if !ok || name == "" || name == told.name {
			q.mu.Unlock()
			continue
		}
		date := shown.Named
		if told.date == date {
			date++
		}
		told.name, told.renamed = name, true
		q.told[guid] = told
		q.mu.Unlock()
		body := append(binary.LittleEndian.AppendUint32(nil, 1), 0) // VALUES update block
		body = append(body, packedGUID(guid)...)
		// UNIT_FIELD_PET_NAME_TIMESTAMP
		if err := world.write(opcode.SMSGUpdateObject, appendViewFields(body, []viewUpdateField{{0x4c, date}})); err != nil {
			return err
		}
	}
	return nil
}

// petName is a minion's own name: the source's, or the server's own word as it
// came by. It is empty while neither has told it.
func (world *worldWire) petName(guid uint64) string {
	pet, _, err := world.questions.pet(guid)
	if err != nil || pet.GUID == 0 || pet.Name != "" {
		return pet.Name
	}
	request := binary.LittleEndian.AppendUint32(nil, uint32(guid>>24)&0xFFFFFF)
	request = binary.LittleEndian.AppendUint64(request, guid)
	_, told, ok := world.recorded.lookup(opcode.CMSGPetNameQuery, request)
	if !ok {
		return ""
	}
	name, _, _ := bytes.Cut(told[4:], []byte{0})
	return string(name)
}

// dated picks the date of an answer. The client takes only a name as old as the
// minion says its name is. For one that was renamed here that is one of two
// dates: ours, or the source's again once it has sent the minion anew. After a
// wrong one the client asks again.
func (q *openQuestions) dated(guid uint64, name string, date uint32) uint32 {
	q.mu.Lock()
	defer q.mu.Unlock()
	told := q.told[guid]
	if told.renamed && told.date == date {
		date++
	}
	if q.told == nil {
		q.told = make(map[uint64]petTold)
	}
	q.told[guid] = petTold{name: name, date: date, renamed: told.renamed}
	return date
}

func (q *openQuestions) pet(guid uint64) (livePet, []byte, error) {
	if q == nil {
		return livePet{}, nil, nil
	}
	q.mu.Lock()
	pet, ok := q.pets[guid]
	if !ok { // The same minion under another GUID: bits 24 to 47 are its number.
		for other, known := range q.pets {
			if other>>24 == guid>>24 && (!ok || known.Named > pet.Named) {
				pet, ok = known, true
			}
		}
	}
	q.mu.Unlock()
	if !ok {
		return livePet{}, nil, nil
	}
	templates, err := creatureTemplates()
	return pet, templates[pet.Entry], err
}

// petNameQuery gives a minion its own name. While the source does not know it,
// the minion is called by its kind, as the client itself does for a creature.
func (world *worldWire) petNameQuery(body []byte) error {
	if len(body) != 12 {
		return nil
	}
	guid := binary.LittleEndian.Uint64(body[4:])
	pet, template, err := world.questions.pet(guid)
	if err != nil {
		return err
	}
	name := world.petName(guid)
	if name == "" && len(template) > 4 {
		kind, _, _ := bytes.Cut(template[4:], []byte{0})
		name = string(kind)
	}
	if name == "" {
		return nil
	}
	reply := append(append(bytes.Clone(body[:4]), name...), 0)
	date := world.questions.dated(guid, name, pet.Named)
	return world.write(opcode.SMSGPetNameQueryResponse, append(binary.LittleEndian.AppendUint32(reply, date), 0))
}

// namedCreatureQuery answers by kind alone. The client knows a kind only from a
// packet of the server's, so this names nothing the server did not show. The
// sampled path also compares GUIDs and models, which a companion can fail.
func (world *worldWire) namedCreatureQuery(body []byte) (bool, error) {
	if len(body) != 12 {
		return false, nil
	}
	templates, err := creatureTemplates()
	if err != nil {
		return false, err
	}
	entry := binary.LittleEndian.Uint32(body)
	if len(templates[entry]) < 77 {
		if world.questions.missing(entry) {
			log.Printf("No name for creature kind %d, asked for %#x", entry, binary.LittleEndian.Uint64(body[4:]))
		}
		return false, nil
	}
	return true, world.write(opcode.SMSGCreatureQueryResponse, templates[entry])
}

// missing reports a kind without a template once.
func (q *openQuestions) missing(entry uint32) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.unknown[entry] || len(q.unknown) >= maxOpenQuestions {
		return false
	}
	if q.unknown == nil {
		q.unknown = make(map[uint32]bool)
	}
	q.unknown[entry] = true
	return true
}

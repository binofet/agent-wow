package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"unicode"
	"unicode/utf8"

	"github.com/agent-wow/agent-wow/internal/observercapture"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

const captureFormat = "warcraft-buddy-packets-v1"
const captureBytes = 64 << 20
const maxTimelineMS = 24 * 60 * 60 * 1000

type capture struct {
	GUID      uint64
	Name      string
	Selection *observercapture.SyntheticSelection
	Packets   []capturePacket
	Complete  bool
}

type capturePacket struct {
	AtMS      *int64 `json:"atMs"`
	AtUS      *int64 `json:"atUs"`
	Sequence  uint64 `json:"sequence"`
	Direction string `json:"direction"`
	Opcode    uint16 `json:"opcode"`
	Payload   []byte `json:"payload"`
	Complete  bool   `json:"complete"`
}

func loadCapture(path string) (*capture, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > captureBytes {
		return nil, errors.New("capture must be a regular file of at most 64 MiB")
	}
	return readCapture(io.LimitReader(file, captureBytes+1))
}

func readCapture(reader io.Reader) (*capture, error) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 2*worldconn.MaxPacketSize)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return nil, err
		}
		return nil, errors.New("empty capture")
	}
	var header struct {
		Format    string                              `json:"format"`
		Source    string                              `json:"source"`
		Selection *observercapture.SyntheticSelection `json:"selection"`
		Revision  string                              `json:"revision"`
		Character struct {
			GUID uint64 `json:"guid,string"`
			Name string `json:"name"`
		} `json:"character"`
	}
	if err := decodeCaptureLine(scanner.Bytes(), &header); err != nil {
		return nil, fmt.Errorf("capture header: %w", err)
	}
	if header.Character.GUID == 0 || header.Character.GUID>>48 != 0 ||
		!validCharacterName(header.Character.Name) {
		return nil, errors.New("unsupported capture format or character identity")
	}
	out := &capture{GUID: header.Character.GUID, Name: header.Character.Name, Selection: header.Selection}
	switch header.Format {
	case captureFormat:
		if header.Selection != nil || header.Source != "" || header.Revision != "" {
			return nil, errors.New("legacy capture contains synthetic metadata")
		}
	case observercapture.SyntheticFormat:
		if header.Source != observercapture.SyntheticSource || header.Selection == nil {
			return nil, errors.New("synthetic capture has no public source or selection metadata")
		}
		character, pose := out.selectionCharacter()
		if liveCharacterList(character, pose) == nil {
			return nil, errors.New("synthetic capture has invalid character selection")
		}
	default:
		return nil, errors.New("unsupported capture format or character identity")
	}
	var lastMS int64
	var lastUS int64
	synthetic := out.Selection != nil
	for line := 2; scanner.Scan(); line++ {
		if out.Complete {
			return nil, fmt.Errorf("capture line %d after completion", line)
		}
		var packet capturePacket
		if err := decodeCaptureLine(scanner.Bytes(), &packet); err != nil {
			return nil, fmt.Errorf("capture line %d: %w", line, err)
		}
		if packet.Complete && packet.AtMS == nil && packet.AtUS == nil && packet.Sequence == 0 &&
			packet.Direction == "" && packet.Opcode == 0 && packet.Payload == nil {
			out.Complete = true
			continue
		}
		if packet.Complete || packet.AtMS == nil || *packet.AtMS < lastMS || *packet.AtMS > maxTimelineMS ||
			len(packet.Payload) > worldconn.MaxPacketSize-2 {
			return nil, fmt.Errorf("invalid capture packet at line %d", line)
		}
		if synthetic {
			if packet.Direction != "server" || !observercapture.SyntheticServerOpcode(packet.Opcode) ||
				packet.AtUS == nil || *packet.AtUS < lastUS || *packet.AtUS/1000 != *packet.AtMS ||
				packet.Sequence != uint64(len(out.Packets)+1) ||
				(len(out.Packets) == 0) != (packet.Opcode == opcode.SMSGLoginVerifyWorld) {
				return nil, fmt.Errorf("invalid synthetic capture packet at line %d", line)
			}
			lastUS = *packet.AtUS
		} else if packet.AtUS != nil || packet.Sequence != 0 ||
			!(packet.Direction == "server" && observercapture.ServerOpcode(packet.Opcode) ||
				packet.Direction == "client" && observercapture.MovementOpcode(uint32(packet.Opcode))) {
			return nil, fmt.Errorf("invalid capture packet at line %d", line)
		}
		lastMS = *packet.AtMS
		if len(out.Packets) == 0 && (packet.Direction != "server" || packet.Opcode != opcode.SMSGLoginVerifyWorld) {
			continue
		}
		if packet.Opcode == opcode.SMSGLoginVerifyWorld || packet.Opcode == opcode.SMSGNewWorld {
			if len(packet.Payload) != 20 || !validPose(packet.Payload[4:]) {
				return nil, fmt.Errorf("invalid world entry at line %d", line)
			}
		}
		out.Packets = append(out.Packets, packet)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(out.Packets) == 0 {
		return nil, errors.New("capture has no initial world entry")
	}
	if synthetic && (len(out.Packets) < 2 ||
		!observercapture.SyntheticSelfCreate(out.GUID, out.Packets[1].Opcode, out.Packets[1].Payload)) {
		return nil, errors.New("synthetic capture has no initial player create")
	}
	return out, nil
}

func (c *capture) selectionCharacter() (ViewCharacter, ViewPose) {
	selection := c.Selection
	character := ViewCharacter{
		GUID: c.GUID, Name: c.Name, Race: selection.Race, Class: selection.Class,
		Gender: selection.Gender, Level: selection.Level, ZoneID: selection.ZoneID,
		Skin: selection.Skin, Face: selection.Face, HairStyle: selection.HairStyle, HairColor: selection.HairColor,
		FacialHair: selection.FacialHair, CustomizationKnown: selection.CustomizationKnown,
	}
	return character, ViewPose{
		MapID: selection.MapID, X: selection.X, Y: selection.Y, Z: selection.Z, Orientation: selection.Orientation,
	}
}

func decodeCaptureLine(line []byte, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errors.New("expected one JSON record")
	}
	return nil
}

func validCharacterName(name string) bool {
	return utf8.ValidString(name) && utf8.RuneCountInString(name) <= 12 && name != "" &&
		bytes.IndexFunc([]byte(name), func(r rune) bool { return !unicode.IsLetter(r) }) == -1
}

func validPose(body []byte) bool {
	if len(body) != 16 {
		return false
	}
	for offset := 0; offset < len(body); offset += 4 {
		value := float64(math.Float32frombits(binary.LittleEndian.Uint32(body[offset:])))
		if math.IsNaN(value) || math.Abs(value) > 40000 {
			return false
		}
	}
	return true
}

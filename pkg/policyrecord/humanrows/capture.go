// Package humanrows rebuilds a player's training rows from an observer
// capture: the raw server packets one companion received. See section 10 of
// docs/policy-interface.md. It is an offline reader and never touches a
// session.
package humanrows

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

const liveFormat = "warcraft-buddy-live-packets-v3"

type captureHeader struct {
	Format    string `json:"format"`
	Character struct {
		GUID string `json:"guid"`
		Name string `json:"name"`
	} `json:"character"`
	SessionID string    `json:"sessionId"`
	StartedAt time.Time `json:"startedAt"`
}

type capturePacket struct {
	AtUs      *int64 `json:"atUs"`
	Direction string `json:"direction"`
	Opcode    uint32 `json:"opcode"`
	Payload   []byte `json:"payload"`
	Sequence  uint64 `json:"sequence"`
	// Terminal row.
	Complete     *bool `json:"complete"`
	Continuation int   `json:"continuation"`
}

// readCapture calls fn for every packet of a live capture and its
// continuation segments (path.1, path.2, ...), with the packet's wall time.
// A capture that ends without its terminal row is read to its last full line.
func readCapture(path string, fn func(header captureHeader, at time.Time, packet capturePacket) error) (captureHeader, error) {
	var first captureHeader
	for segment := 0; ; segment++ {
		name := path
		if segment != 0 {
			name = path + "." + strconv.Itoa(segment)
		}
		file, err := os.Open(name)
		if err != nil {
			if segment != 0 && errors.Is(err, os.ErrNotExist) {
				return first, nil
			}
			return first, err
		}
		var source io.Reader = file
		if strings.HasSuffix(name, ".gz") {
			if source, err = gzip.NewReader(file); err != nil {
				file.Close()
				return first, err
			}
		}
		reader := bufio.NewReaderSize(source, 1<<20)
		var header captureHeader
		continued := false
		for line := 0; ; line++ {
			raw, err := reader.ReadBytes('\n')
			if len(raw) != 0 && raw[len(raw)-1] == '\n' {
				if line == 0 {
					if json.Unmarshal(raw, &header) != nil || header.Format != liveFormat {
						file.Close()
						return first, fmt.Errorf("%s is not a %s capture", name, liveFormat)
					}
					if segment == 0 {
						first = header
					}
					continue
				}
				var packet capturePacket
				if json.Unmarshal(raw, &packet) != nil {
					break
				}
				if packet.Complete != nil {
					continued = packet.Continuation != 0
					break
				}
				if packet.AtUs == nil {
					continue
				}
				if err := fn(first, header.StartedAt.Add(time.Duration(*packet.AtUs)*time.Microsecond), packet); err != nil {
					file.Close()
					return first, err
				}
			}
			if err != nil {
				break
			}
		}
		file.Close()
		if !continued {
			return first, nil
		}
	}
}

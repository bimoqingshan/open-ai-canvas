// Package eventstream decodes the event and data fields of upstream SSE responses.
package eventstream

import (
	"bytes"
	"strings"
)

const (
	maxSSELineBytes  = 4 << 20
	maxSSEEventBytes = 8 << 20
)

// Decoder belongs to one response. Discard it on EOF: only a blank line
// dispatches an event, even when the final data line contains valid JSON.
type Decoder struct {
	line          bytes.Buffer
	lineOverflow  bool
	eventOverflow bool
	dataBytes     int
	afterCR       bool
	started       bool
	event         string
	data          []string
}

func (d *Decoder) writeLineBytes(chunk []byte) {
	if d.lineOverflow {
		return
	}
	if d.line.Len()+len(chunk) > maxSSELineBytes {
		d.lineOverflow = true
		d.eventOverflow = true
		d.line.Reset()
		return
	}
	d.line.Write(chunk)
}

func (d *Decoder) Feed(chunk []byte, emit func(event, data string)) {
	for len(chunk) > 0 {
		if d.afterCR {
			d.afterCR = false
			if chunk[0] == '\n' {
				chunk = chunk[1:]
				continue
			}
		}
		end := bytes.IndexAny(chunk, "\r\n")
		if end < 0 {
			d.writeLineBytes(chunk)
			return
		}
		d.writeLineBytes(chunk[:end])
		d.afterCR = chunk[end] == '\r'
		chunk = chunk[end+1:]
		if d.lineOverflow {
			d.lineOverflow = false
			d.line.Reset()
			continue
		}
		line := d.line.String()
		d.line.Reset()
		if !d.started {
			line = strings.TrimPrefix(line, "\uFEFF")
			d.started = true
		}
		if line == "" {
			if !d.eventOverflow && len(d.data) > 0 {
				emit(d.event, strings.Join(d.data, "\n"))
			}
			d.event, d.data, d.dataBytes, d.eventOverflow = "", nil, 0, false
			continue
		}
		if d.eventOverflow {
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		switch field {
		case "data":
			v := strings.TrimPrefix(value, " ")
			if d.dataBytes+len(v) > maxSSEEventBytes {
				d.eventOverflow = true
				d.data = nil
				d.dataBytes = 0
				continue
			}
			d.data = append(d.data, v)
			d.dataBytes += len(v)
		case "event":
			d.event = strings.TrimPrefix(value, " ")
		}
	}
}

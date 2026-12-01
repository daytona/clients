// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"bytes"
	"strings"
	"unicode/utf8"
)

// A span coalesces complete characters from one frame. The first character can
// contain bytes held from a previous frame; its cursor carries those bytes.
type outputSpan struct {
	before    *logCursor
	channel   logChannel
	data      []byte
	cost      int
	sequence  int
	carried   int
	continued bool
}

type outputWindow struct {
	head       [2]strings.Builder
	tail       []outputSpan
	headBytes  int
	tailBytes  int
	headLimit  int
	tailLimit  int
	cut        *logCursor
	omitted    int
	cutStreams [2]bool
	metadata   int
	checkpoint *outputCheckpoint
}

type outputAtom struct {
	raw      []byte
	channel  logChannel
	before   logCursor
	sequence int
}

func (w *outputWindow) append(atom outputAtom) bool {
	raw, ch, before := atom.raw, atom.channel, atom.before
	cost := len(raw)
	if !before.Continued[ch] {
		cost += len(ch.prefix())
	}
	if w.cut == nil && w.headBytes+cost <= w.headLimit {
		if !before.Continued[ch] {
			w.head[ch.stream()].WriteString(ch.prefix())
		}
		r, _ := utf8.DecodeRune(raw)
		w.head[ch.stream()].WriteRune(r)
		w.headBytes += cost
		return true
	}
	if w.cut == nil {
		copyCursor := before
		w.cut = &copyCursor
	}
	if w.tailLimit == 0 {
		return false
	}
	w.appendTail(atom, cost)
	w.tailBytes += cost
	for w.tailBytes > w.tailLimit {
		w.trimTail()
	}
	return true
}

func (w *outputWindow) appendTail(atom outputAtom, cost int) {
	carried := min(len(atom.raw), len(atom.before.Held[atom.channel]))
	if len(w.tail) > 0 {
		last := &w.tail[len(w.tail)-1]
		contiguous := last.sequence+len(last.data)-last.carried == atom.sequence && carried == 0
		sameFrame := w.checkpoint != nil || last.before.Position.After == atom.before.Position.After
		if last.channel == atom.channel && contiguous && sameFrame {
			last.data = append(last.data, atom.raw...)
			last.cost += cost
			return
		}
	}
	next := outputSpan{
		channel: atom.channel, data: bytes.Clone(atom.raw), cost: cost, sequence: atom.sequence,
		carried: carried, continued: atom.before.Continued[atom.channel],
	}
	if w.checkpoint == nil {
		cursor := atom.before
		next.before = &cursor
		w.metadata += cursorMemory(next.before)
	}
	w.tail = append(w.tail, next)
	if w.metadata > 64<<10 {
		first := w.tail[0]
		w.checkpoint = &outputCheckpoint{cursor: *first.before, sequence: first.sequence}
		for i := range w.tail {
			w.tail[i].before = nil
		}
		w.metadata = 0
	}
}

func (w *outputWindow) trimTail() {
	first := &w.tail[0]
	_, size := utf8.DecodeRune(first.data)
	cost := size
	if !first.continued {
		cost += len(first.channel.prefix())
	}
	consumed := max(0, size-first.carried)
	first.sequence += consumed
	first.carried = max(0, first.carried-size)
	first.continued = first.data[0] != '\n'
	if first.before != nil {
		first.before.Position.Offset += consumed
		if held := first.before.Held[first.channel]; len(held) > size {
			first.before.Held[first.channel] = bytes.Clone(held[size:])
		} else {
			first.before.Held[first.channel] = nil
		}
		first.before.Continued[first.channel] = first.continued
	}
	first.data = first.data[size:]
	first.cost -= cost
	w.tailBytes -= cost
	w.omitted += size
	w.cutStreams[first.channel.stream()] = true
	if len(first.data) == 0 {
		if w.checkpoint == nil {
			w.metadata -= cursorMemory(first.before)
		}
		w.tail[0] = outputSpan{}
		w.tail = w.tail[1:]
	}
}

// A character crossing the tail boundary belongs to the omitted interval.
// Move that boundary forward to a decoder boundary, never print half a rune.
func (w *outputWindow) alignTail() {
	if w.omitted == 0 {
		return
	}
	for len(w.tail) > 0 && w.tail[0].before != nil {
		held := w.tail[0].before.Held
		lastCrossing := -1
		for i, span := range w.tail {
			if len(held[span.channel]) > 0 {
				lastCrossing = i
				held[span.channel] = nil
			}
		}
		if lastCrossing < 0 {
			return
		}
		// Pending channels that never complete in the tail remain in next_cursor;
		// they must not discard otherwise valid output from another channel.
		for range lastCrossing {
			bytes := w.tail[0].cost
			for bytes > 0 {
				old := w.tailBytes
				w.trimTail()
				bytes -= old - w.tailBytes
			}
		}
		w.trimTail()
	}
}

func renderSpans(spans []outputSpan) [2]string {
	var out [2]strings.Builder
	for _, span := range spans {
		target := &out[span.channel.stream()]
		continued := span.continued
		for raw := span.data; len(raw) > 0; {
			r, size := utf8.DecodeRune(raw)
			if !continued {
				target.WriteString(span.channel.prefix())
			}
			target.WriteRune(r)
			continued = r != '\n'
			raw = raw[size:]
		}
	}
	return [2]string{out[0].String(), out[1].String()}
}

func (w *outputWindow) headText() [2]string {
	return [2]string{w.head[0].String(), w.head[1].String()}
}

func cursorMemory(cursor *logCursor) int {
	if cursor == nil {
		return 0
	}
	// Includes fixed slice/array storage and the bounded held-byte allocations.
	return 320 + len(cursor.Position.After)
}

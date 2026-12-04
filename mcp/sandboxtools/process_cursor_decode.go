// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

func (c *logCursor) scan(s *jsonScanner) error {
	seen := make(map[string]bool)
	err := s.object(func(key string) error {
		if seen[key] {
			return errJSONSyntax
		}
		seen[key] = true
		switch key {
		case "v":
			return scanProcessMember(s, &c.Version)
		case "mode":
			return scanProcessMember(s, &c.Mode)
		case "position":
			return c.Position.scan(s)
		case "held":
			return scanCursorChannels(s, &c.Held, scanCursorHeld)
		case "continued":
			return scanCursorChannels(s, &c.Continued, scanProcessMember[bool])
		case "end":
			end := new(logPosition)
			if err := end.scan(s); err != nil {
				return err
			}
			c.End = end
		default:
			return errJSONSyntax
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, key := range []string{"v", "mode", "position", "held", "continued"} {
		if !seen[key] {
			return errJSONSyntax
		}
	}
	return nil
}

func scanCursorChannels[T any](s *jsonScanner, channels *[logChannels]T, member func(*jsonScanner, *T) error) error {
	index := 0
	if err := s.array(func() error {
		if index >= len(channels) {
			return errJSONSyntax
		}
		if err := member(s, &channels[index]); err != nil {
			return err
		}
		index++
		return nil
	}); err != nil {
		return err
	}
	if index != len(channels) {
		return errJSONSyntax
	}
	return nil
}

func scanCursorHeld(s *jsonScanner, held *[]byte) error {
	// A null entry denotes a channel with no buffered bytes.
	if s.peek() == 'n' {
		return s.skip()
	}
	return scanProcessMember(s, held)
}

func (p *logPosition) scan(s *jsonScanner) error {
	var after, offset bool
	err := s.object(func(key string) error {
		switch key {
		case "after":
			if after {
				return errJSONSyntax
			}
			after = true
			return scanProcessMember(s, &p.After)
		case "offset":
			if offset {
				return errJSONSyntax
			}
			offset = true
			return scanProcessMember(s, &p.Offset)
		default:
			return errJSONSyntax
		}
	})
	if err != nil {
		return err
	}
	if !after || !offset {
		return errJSONSyntax
	}
	return nil
}

// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"net/http"
)

// ComputerUseMouse controls the desktop pointer.
type ComputerUseMouse struct{ s *Sandbox }

// ComputerUsePoint is a location in desktop pixels.
type ComputerUsePoint struct {
	// X is the horizontal position in pixels.
	X int `json:"x"`
	// Y is the vertical position in pixels.
	Y int `json:"y"`
}

// ComputerUseMouseButton selects a pointer button.
type ComputerUseMouseButton string

const (
	// ComputerUseMouseButtonUnknown is an unrecognized button.
	ComputerUseMouseButtonUnknown ComputerUseMouseButton = "unknown"
	// ComputerUseMouseButtonLeft is the primary button.
	ComputerUseMouseButtonLeft ComputerUseMouseButton = "left"
	// ComputerUseMouseButtonRight is the secondary button.
	ComputerUseMouseButtonRight ComputerUseMouseButton = "right"
	// ComputerUseMouseButtonMiddle is the middle button.
	ComputerUseMouseButtonMiddle ComputerUseMouseButton = "middle"
)

// ComputerUseScrollDirection selects the scroll direction.
type ComputerUseScrollDirection string

const (
	// ComputerUseScrollUnknown is an unrecognized direction.
	ComputerUseScrollUnknown ComputerUseScrollDirection = "unknown"
	// ComputerUseScrollUp scrolls upward.
	ComputerUseScrollUp ComputerUseScrollDirection = "up"
	// ComputerUseScrollDown scrolls downward.
	ComputerUseScrollDown ComputerUseScrollDirection = "down"
	// ComputerUseScrollLeft scrolls horizontally to the left.
	ComputerUseScrollLeft ComputerUseScrollDirection = "left"
	// ComputerUseScrollRight scrolls horizontally to the right.
	ComputerUseScrollRight ComputerUseScrollDirection = "right"
)

// ComputerUseClickOptions selects a mouse button, click count and held modifiers.
type ComputerUseClickOptions struct {
	// Button defaults to left.
	Button ComputerUseMouseButton `json:"button,omitempty"`
	// Double performs a double click when true.
	Double bool `json:"double,omitempty"`
	// Clicks is the number of clicks, 1 to 10, and wins over Double; zero leaves it to Double.
	Clicks int `json:"clicks,omitempty"`
	// Modifiers are held for the clicks and released afterwards, except one already held
	// by Keyboard().Down; empty holds none.
	Modifiers []ComputerUseKeyboardModifier `json:"modifiers,omitempty"`
}

// ComputerUseMouseButtonOptions selects the button Down presses or Up releases.
type ComputerUseMouseButtonOptions struct {
	// Button defaults to left.
	Button ComputerUseMouseButton
	// Position, when set, is where the pointer moves first; nil keeps the pointer where it is.
	Position *ComputerUsePoint
}

// ComputerUseDrag is a pointer movement between two desktop locations.
type ComputerUseDrag struct {
	// Start is the initial pointer location.
	Start ComputerUsePoint
	// End is the destination.
	End ComputerUsePoint
}

// ComputerUseDragOptions selects the held button and modifiers.
type ComputerUseDragOptions struct {
	// Button defaults to left.
	Button ComputerUseMouseButton
	// Modifiers are held for the drag and released afterwards, except one already held
	// by Keyboard().Down; empty holds none.
	Modifiers []ComputerUseKeyboardModifier
}

// ComputerUseScroll is a scroll gesture at a desktop point.
type ComputerUseScroll struct {
	// Position is where to scroll.
	Position ComputerUsePoint
	// Direction is up or down, or left or right to scroll horizontally.
	Direction ComputerUseScrollDirection
}

// ComputerUseScrollOptions controls scroll distance and held modifiers.
type ComputerUseScrollOptions struct {
	// Amount is the scroll amount; nil uses the server default.
	Amount *int
	// Modifiers are held for the scroll and released afterwards, except one already held
	// by Keyboard().Down; empty holds none.
	Modifiers []ComputerUseKeyboardModifier
}

// ComputerUseScrollResult reports whether scrolling succeeded.
type ComputerUseScrollResult struct {
	// Success is the server-reported result.
	Success bool
}

// Position reads the pointer's current pixel coordinates.
func (m *ComputerUseMouse) Position(ctx context.Context) (*ComputerUsePoint, error) {
	raw, err := desktopRead(ctx, m.s, toolboxRequest{Path: "/computeruse/mouse/position"})
	if err != nil {
		return nil, err
	}
	return parseDesktopPoint(raw)
}

// Move moves the pointer to position and returns the resulting coordinates.
func (m *ComputerUseMouse) Move(ctx context.Context, position ComputerUsePoint) (*ComputerUsePoint, error) {
	raw, err := desktopRead(ctx, m.s, toolboxRequest{
		Method: http.MethodPost, Path: "/computeruse/mouse/move", Body: position,
	})
	if err != nil {
		return nil, err
	}
	return parseDesktopPoint(raw)
}

// Click clicks at position. Nil options select a single left click.
func (m *ComputerUseMouse) Click(
	ctx context.Context, position ComputerUsePoint, opts *ComputerUseClickOptions,
) (*ComputerUsePoint, error) {
	body := struct {
		ComputerUsePoint
		*ComputerUseClickOptions
	}{ComputerUsePoint: position, ComputerUseClickOptions: opts}
	raw, err := desktopRead(ctx, m.s, toolboxRequest{
		Method: http.MethodPost, Path: "/computeruse/mouse/click", Body: body,
	})
	if err != nil {
		return nil, err
	}
	return parseDesktopPoint(raw)
}

// Down presses a button and holds it until Up, or until the desktop stops or restarts,
// and returns the pointer position. Nil options press left where the pointer is.
// Pressing a button that is already held does nothing.
func (m *ComputerUseMouse) Down(ctx context.Context, opts *ComputerUseMouseButtonOptions) (*ComputerUsePoint, error) {
	raw, err := desktopRead(ctx, m.s, toolboxRequest{
		Method: http.MethodPost, Path: "/computeruse/mouse/down", Body: mouseButtonBody(opts),
	})
	if err != nil {
		return nil, err
	}
	return parseDesktopPoint(raw)
}

// Up releases a button held by Down and returns the pointer position. Nil options
// release left where the pointer is. Releasing a button that is not held does nothing.
func (m *ComputerUseMouse) Up(ctx context.Context, opts *ComputerUseMouseButtonOptions) (*ComputerUsePoint, error) {
	raw, err := desktopRead(ctx, m.s, toolboxRequest{
		Method: http.MethodPost, Path: "/computeruse/mouse/up", Body: mouseButtonBody(opts),
	})
	if err != nil {
		return nil, err
	}
	return parseDesktopPoint(raw)
}

type mouseButtonRequest struct {
	Button ComputerUseMouseButton `json:"button,omitempty"`
	X      *int                   `json:"x,omitempty"`
	Y      *int                   `json:"y,omitempty"`
}

func mouseButtonBody(opts *ComputerUseMouseButtonOptions) mouseButtonRequest {
	var body mouseButtonRequest
	if opts == nil {
		return body
	}
	body.Button = opts.Button
	if opts.Position != nil {
		x, y := opts.Position.X, opts.Position.Y
		body.X, body.Y = &x, &y
	}
	return body
}

// Drag holds a button while dragging between two points.
func (m *ComputerUseMouse) Drag(
	ctx context.Context, gesture ComputerUseDrag, opts *ComputerUseDragOptions,
) (*ComputerUsePoint, error) {
	body := struct {
		StartX    int                           `json:"startX"`
		StartY    int                           `json:"startY"`
		EndX      int                           `json:"endX"`
		EndY      int                           `json:"endY"`
		Button    ComputerUseMouseButton        `json:"button,omitempty"`
		Modifiers []ComputerUseKeyboardModifier `json:"modifiers,omitempty"`
	}{StartX: gesture.Start.X, StartY: gesture.Start.Y, EndX: gesture.End.X, EndY: gesture.End.Y}
	if opts != nil {
		body.Button = opts.Button
		body.Modifiers = opts.Modifiers
	}
	raw, err := desktopRead(ctx, m.s, toolboxRequest{
		Method: http.MethodPost, Path: "/computeruse/mouse/drag", Body: body,
	})
	if err != nil {
		return nil, err
	}
	return parseDesktopPoint(raw)
}

// Scroll scrolls at a point. Nil options use the server's default amount.
func (m *ComputerUseMouse) Scroll(
	ctx context.Context, gesture ComputerUseScroll, opts *ComputerUseScrollOptions,
) (*ComputerUseScrollResult, error) {
	body := struct {
		ComputerUsePoint
		Direction ComputerUseScrollDirection    `json:"direction"`
		Amount    *int                          `json:"amount,omitempty"`
		Modifiers []ComputerUseKeyboardModifier `json:"modifiers,omitempty"`
	}{ComputerUsePoint: gesture.Position, Direction: gesture.Direction}
	if opts != nil {
		body.Amount = opts.Amount
		body.Modifiers = opts.Modifiers
	}
	raw, err := desktopRead(ctx, m.s, toolboxRequest{
		Method: http.MethodPost, Path: "/computeruse/mouse/scroll", Body: body,
	})
	if err != nil {
		return nil, err
	}
	d := decodeDesktop(raw)
	result := &ComputerUseScrollResult{Success: d.boolean("success")}
	if d.err != nil {
		return nil, d.err
	}
	return result, nil
}

package desktop

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"math"
	"slices"
	"strings"
	"unicode/utf8"
)

// Loaded only for explicitly selected foreground operations.
//
//go:embed foreground_native.cs
var foregroundBaseSource string

var foregroundNativeSource = foregroundBaseSource + "\n" + nativeTargetsSource

var _ ForegroundProvider = (*nativeProvider)(nil)

func nativeInputInterrupted(markers []byte) bool {
	return bytes.LastIndex(markers, []byte("aha_input_begin;")) > bytes.LastIndex(markers, []byte("aha_input_end;"))
}

func (p *nativeProvider) foregroundCall(ctx context.Context, req nativeRequest) (nativeResponse, error) {
	return p.callSource(ctx, req, nativeSource+"\n"+foregroundNativeSource)
}

func (p *nativeProvider) NewDesktop(ctx context.Context) (Window, error) {
	result, err := p.foregroundCall(ctx, nativeRequest{Operation: "foreground_new_desktop"})
	if err == nil && (!strings.HasPrefix(result.Window.ID, "desktop:") || result.Window.Kind != "desktop") {
		return Window{}, errors.New("desktop desktop_creation_unverified")
	}
	return result.Window, err
}

func (p *nativeProvider) ObserveForeground(ctx context.Context, window Window) (Observation, error) {
	if window.ID == "" || len(window.ID) > 128 {
		return Observation{}, errors.New("desktop invalid_request")
	}
	result, err := p.foregroundCall(ctx, nativeRequest{Operation: "foreground_observe", WindowID: window.ID})
	if err == nil && (result.Observation.Window.ID != window.ID || result.Observation.Surface == "") {
		return Observation{}, errors.New("desktop observation target mismatch")
	}
	return result.Observation, err
}

func (p *nativeProvider) ActForeground(ctx context.Context, window Window, action Action, observation Observation) error {
	if window.ID == "" || len(window.ID) > 128 || observation.Window.ID != window.ID ||
		observation.Surface == "" || len(observation.Surface) > 2048 || action.ElementID != "$surface" {
		return errors.New("desktop invalid_request")
	}
	if !slices.Contains(observation.InputActions, action.Kind) {
		if desktopPointerRecoverable(window, observation.ControlError) && (action.Kind == "text" || action.Kind == "key") {
			return errors.New("desktop foreground_outside_monitor")
		}
		return errors.New("desktop invalid_request")
	}
	if err := validateNativeForegroundAction(action, observation.Width, observation.Height); err != nil {
		return err
	}
	if action.Kind == "key" {
		normalized, _, ok := normalizeForegroundKeys(action.Keys)
		if !ok {
			return errors.New("desktop invalid_request")
		}
		action.Keys = normalized
	}
	_, err := p.foregroundCall(ctx, nativeRequest{
		Operation: "foreground_act", WindowID: window.ID, Action: action,
		Surface: observation.Surface, Width: observation.Width, Height: observation.Height,
	})
	return err
}

func validateNativeForegroundAction(a Action, width, height int) error {
	invalid := errors.New("desktop invalid_request")
	for _, n := range []float64{a.X, a.Y, a.EndX, a.EndY, a.DeltaX, a.DeltaY} {
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return invalid
		}
	}
	point := func(x, y float64) bool { return x >= 0 && y >= 0 && x < float64(width) && y < float64(height) }
	mouse := a.Kind == "click" || a.Kind == "double_click" || a.Kind == "move" || a.Kind == "drag" || a.Kind == "scroll"
	if mouse && !point(a.X, a.Y) {
		return invalid
	}
	if !mouse && (a.X != 0 || a.Y != 0) || a.Kind != "drag" && (a.EndX != 0 || a.EndY != 0) ||
		a.Kind != "scroll" && (a.DeltaX != 0 || a.DeltaY != 0) ||
		a.Kind != "text" && a.Value != "" || a.Kind != "key" && len(a.Keys) != 0 {
		return invalid
	}
	if a.Kind == "click" || a.Kind == "double_click" || a.Kind == "drag" {
		if a.Button != "" && a.Button != "left" && a.Button != "right" && a.Button != "middle" {
			return invalid
		}
	} else if a.Kind == "move" {
		if a.Button != "" {
			return invalid
		}
	} else if a.Button != "" {
		return invalid
	}
	switch a.Kind {
	case "focus":
	case "click", "double_click", "move":
	case "drag":
		if !point(a.EndX, a.EndY) {
			return invalid
		}
	case "scroll":
		if math.Abs(a.DeltaX) > 2400 || math.Abs(a.DeltaY) > 2400 || (a.DeltaX == 0 && a.DeltaY == 0) {
			return invalid
		}
	case "text":
		if a.Value == "" || !utf8.ValidString(a.Value) || len(a.Value) > 4096 {
			return invalid
		}
		for _, r := range a.Value {
			if r < 32 && r != '\r' && r != '\n' && r != '\t' || r == 127 {
				return invalid
			}
		}
	case "key":
		return validateNativeKeys(a.Keys)
	default:
		return errors.New("desktop unsupported_action")
	}
	return nil
}

func validateNativeKeys(keys []string) error {
	_, unsafe, ok := normalizeForegroundKeys(keys)
	if unsafe {
		return errors.New("desktop unsafe_key_chord")
	}
	if !ok {
		return errors.New("desktop invalid_request")
	}
	return nil
}

package desktop

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"time"
)

// StreamChanges belongs to one socket's capture loop. It retains no pixels,
// encoded images or action receipts. Reset after a dropped presentation.
type StreamChanges struct {
	stream             string
	epoch              uint64
	profile            FrameOptions
	lastSent           time.Time
	refined            bool
	surface, pixelHash string
	signature          [32]byte
}

// ObserveStreamUpdate returns an empty observation (no ID) for an unchanged
// preview. No receipt is minted in this case: idle probes cannot evict the
// viewer's displayed frame from its 64-snapshot window.
func (m *Manager) ObserveStreamUpdate(ctx context.Context, taskID, sessionID, actor string, options FrameOptions, changes *StreamChanges) (Observation, error) {
	options, err := NormalizeFrameOptions(options)
	if err != nil {
		return Observation{}, err
	}
	return m.observe(ctx, taskID, sessionID, actor, &options, true, changes)
}

func (c *StreamChanges) prepare(op *captureOperation, options *FrameOptions, now time.Time) {
	if c.stream != op.streamID || c.epoch != op.epoch || c.profile != *options {
		*c = StreamChanges{stream: op.streamID, epoch: op.epoch, profile: *options}
	}
	elapsed := now.Sub(c.lastSent)
	// Refine once after a quiet interval. Respect the reduced network tiers.
	refine := !c.lastSent.IsZero() && (c.refined || elapsed >= 500*time.Millisecond) && options.Quality >= 75
	if refine {
		options.MaxWidth, options.MaxHeight, options.Quality = 1920, 1080, 85
	}
	options.track = true
	if !c.lastSent.IsZero() && elapsed < 3*time.Second && refine == c.refined {
		options.compare = true
		options.previousHash, options.previousSurface = c.pixelHash, c.surface
	}
}

// Providers without native change detection compare encoded bytes and the
// full metadata outside the manager lock. Never suppress an access transition.
func previewSignature(o Observation) [32]byte {
	var digest [32]byte
	if o.pixelHash == "" {
		digest = sha256.Sum256([]byte(o.Image))
	}
	o.Image = ""
	metadata, _ := json.Marshal(o)
	return sha256.Sum256(append(metadata, digest[:]...))
}

func (c *StreamChanges) unchanged(o Observation, options FrameOptions, signature [32]byte, now time.Time) bool {
	if o.CaptureError != "" || o.ControlError != "" || o.Surface == "" || o.Image == "" && !o.unchanged {
		*c = StreamChanges{}
		return false
	}
	if options.compare && (o.unchanged || signature == c.signature && o.pixelHash == c.pixelHash) {
		return true
	}
	c.surface, c.pixelHash, c.signature = o.Surface, o.pixelHash, signature
	c.lastSent = now
	// On spontaneous motion, return to the negotiated active tier.
	c.refined = options.Quality == 85 && (!c.refined || !options.compare)
	return false
}

// StreamInputFinished broadcasts completion without waiting on socket writes.
// Intermediate events coalesce while the capture lane is occupied. This only
// wakes a timer. The next capture still requires a live stream lease.
func (m *Manager) StreamInputFinished(taskID, sessionID string, revision uint64) <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry := m.sessions[taskID]
	if entry == nil || entry.ID != sessionID || entry.Revision != revision || len(entry.streams) == 0 {
		return nil
	}
	if entry.inputFinished == nil {
		entry.inputFinished = make(chan struct{})
	}
	return entry.inputFinished
}

package browser

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"net/url"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// View pins both generations and the exact task window. Only the server
// chooses the host identifiers. Re-check the binding even for an idle view.
type View struct {
	bindDocument, bindEditor, bindPaste                    bool
	service                                                *Service
	profile, session, grant, tab, hostSession, hostTab, id string
}

func (s *Service) OwnerView(ctx context.Context, grantID, tabID string) (*View, error) {
	grant, tab, err := s.authorize(ctx, grantID, domain.BrowserCapabilitySnapshot, tabID)
	if err != nil {
		return nil, err
	}
	session, err := s.sessionForGrant(ctx, grant)
	if err != nil {
		return nil, err
	}
	if tab == nil || tab.HostTabID == "" || session.HostSessionID == "" {
		return nil, conflict("browser_session_changed", "浏览器会话已更换")
	}
	return &View{service: s, profile: grant.ProfileID, session: grant.SessionID, grant: grant.ID,
		tab: tab.ID, hostSession: session.HostSessionID, hostTab: tab.HostTabID}, nil
}

func (v *View) Check(ctx context.Context) error {
	current, err := v.service.OwnerView(ctx, v.grant, v.tab)
	if err != nil {
		return err
	}
	current.id, current.bindDocument, current.bindEditor, current.bindPaste = v.id, v.bindDocument, v.bindEditor, v.bindPaste
	if *current != *v {
		return conflict("browser_session_changed", "浏览器会话已更换")
	}
	return nil
}

type viewHost interface {
	openView(context.Context, *View) (io.ReadCloser, error)
}

func (v *View) Open(ctx context.Context, bindDocument, bindEditor, bindPaste bool) (io.ReadCloser, error) {
	host, ok := v.service.host.(viewHost)
	if !ok {
		return nil, errors.New("browser stream unavailable")
	}
	v.id = domain.NewID("view")
	v.bindDocument, v.bindEditor = bindDocument, bindDocument && bindEditor
	v.bindPaste = v.bindEditor && bindPaste
	return host.openView(ctx, v)
}

func (m *HostManager) openView(ctx context.Context, v *View) (io.ReadCloser, error) {
	h, err := m.available()
	if err != nil {
		return nil, err
	}
	return h.openView(ctx, v)
}

func (h *HTTPHost) openView(ctx context.Context, v *View) (io.ReadCloser, error) {
	path := profilePath(v.profile) + "/tabs/" + url.PathEscape(v.hostTab) + "/view"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.baseURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	req.Header.Set("X-AHA2-Session-ID", v.hostSession)
	req.Header.Set("X-AHA2-Grant", v.grant)
	req.Header.Set("X-AHA2-View", v.id)
	if v.bindPaste {
		req.Header.Set("X-AHA2-View-Format", "paste32")
	} else if v.bindEditor {
		req.Header.Set("X-AHA2-View-Format", "editor32")
	} else if v.bindDocument {
		req.Header.Set("X-AHA2-View-Format", "epoch32")
	}
	resp, err := h.streamClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/octet-stream" ||
		(v.bindDocument && resp.Header.Get("X-AHA2-View-Format") != req.Header.Get("X-AHA2-View-Format")) {
		resp.Body.Close()
		return nil, errors.New("browser stream unavailable")
	}
	return resp.Body, nil
}

// Length | CSS width | CSS height | optional document epoch | optional editor and paste IDs | JPEG/PNG. The socket replaces length
// with a sequence number. Keep the image binary on both legs.
func (v *View) ReadFrame(r io.Reader) ([]byte, error) {
	var header [20]byte
	offset := 8
	if v.bindPaste {
		offset = 20
	} else if v.bindEditor {
		offset = 16
	} else if v.bindDocument {
		offset = 12
	}
	if _, err := io.ReadFull(r, header[:offset]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(header[:])
	if n < 2 || n > maxHostFrameBytes || binary.BigEndian.Uint16(header[4:]) == 0 || binary.BigEndian.Uint16(header[6:]) == 0 {
		return nil, errors.New("invalid browser frame")
	}
	if v.bindDocument && binary.BigEndian.Uint32(header[8:]) == 0 {
		return nil, errors.New("missing document identity")
	}
	frame := make([]byte, offset+int(n))
	copy(frame, header[:offset])
	_, err := io.ReadFull(r, frame[offset:])
	return frame, err
}

func (v *View) Input(ctx context.Context, actor string, action HostAction, width, height int) error {
	if v.id == "" || (action.pasteTarget != 0 && !v.bindPaste) || (action.editorID != 0 && !v.bindEditor) || (v.bindDocument && (action.documentEpoch == 0 || action.documentEpoch > 1<<32-1)) || action.Ref != "" || action.WaitMS != 0 || width < 1 || height < 1 || width > 65535 || height > 65535 {
		return badRequest("browser_action_invalid", "画面或操作无效")
	}
	if err := v.Check(ctx); err != nil {
		return err
	}
	action.viewID, action.width, action.height = v.id, width, height
	_, err := v.service.ActOwner(ctx, actor, v.grant, v.tab, action)
	return err
}

// WithDocument binds fallback input to the document in the displayed frame.
func (a HostAction) WithDocument(epoch uint64) HostAction {
	a.documentEpoch = epoch
	return a
}

// WithEditor preserves the focused control associated with a displayed frame.
// It is never a substitute for the grant, view, viewport or document checks.
func (a HostAction) WithEditor(id uint32) HostAction {
	a.editorID = id
	return a
}

// WithPasteTarget identifies the field in the image displayed at initiation.
func (a HostAction) WithPasteTarget(target uint32) HostAction {
	a.pasteTarget = target
	return a
}

// WithPastePart keeps the order of chunks in a single owner clipboard edit.
func (a HostAction) WithPastePart(id uint32, part, parts int) HostAction {
	a.pasteID, a.part, a.parts = id, part, parts
	return a
}

// WithViewport pins an HTTP fallback action to the CSS dimensions the owner
// saw. Both transports accept only complete mouse gestures.
func (a HostAction) WithViewport(width, height int) HostAction {
	a.width, a.height = width, height
	return a
}

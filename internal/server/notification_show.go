package server

import (
	"context"
	"strings"
	"time"
	"unicode"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/config"
	"github.com/kazuph/ikesu/internal/endpoint"
)

// Explicit API notification limits from FIX-1; background cooldown is separate.
const apiNotificationInterval = time.Second

func notificationText(text string, limit int) string {
	out := make([]rune, 0, limit)
	space := false
	for _, r := range text {
		if r == '\n' || r == '\r' || r == '\t' {
			r = ' '
		} else if unicode.IsControl(r) {
			continue
		}
		if unicode.IsSpace(r) {
			if space {
				continue
			}
			r, space = ' ', true
		} else {
			space = false
		}
		out = append(out, r)
		if len(out) == limit {
			break
		}
	}
	return strings.TrimSpace(string(out))
}

// notificationDelivery is what notification.show decided on the app loop and
// still has to write to the foreground client. Those writes wait for the
// client, so the API path performs them outside the app loop (server.go: send
// is only for use outside the app loop).
type notificationDelivery struct {
	client   *clientConn
	messages []clientMsg
	// unsupported is returned after the writes instead of a success.
	unsupported           *api.Response
	title, body, position string
	ikesu                 bool
}

// notificationShow answers notification.show on the app loop, writing to the
// foreground client synchronously. The API uses notificationShowOffLoop.
func (s *Server) notificationShow(req *api.Request) api.Response {
	response, delivery := s.prepareNotificationShow(req)
	if delivery == nil {
		return response
	}
	defer s.apiNotificationInFlight.Store(false)
	if failed := s.writeNotification(req, delivery); failed != nil {
		return *failed
	}
	return s.finishNotificationShow(req, delivery)
}

// notificationShowOffLoop decides and commits on the app loop but waits for
// the client writes on the caller's goroutine, so a client that stopped
// reading holds only this request and never the app loop.
func (s *Server) notificationShowOffLoop(ctx context.Context, req *api.Request) api.Response {
	var response api.Response
	var delivery *notificationDelivery
	if !s.app.DoContext(ctx, func() { response, delivery = s.prepareNotificationShow(req) }) || delivery == nil {
		return response
	}
	defer s.apiNotificationInFlight.Store(false)
	if failed := s.writeNotification(req, delivery); failed != nil {
		return *failed
	}
	s.app.DoContext(ctx, func() { response = s.finishNotificationShow(req, delivery) })
	return response
}

// prepareNotificationShow runs on the app loop. It either answers at once or
// returns the delivery, reserving the API notification slot until the
// caller releases apiNotificationInFlight.
func (s *Server) prepareNotificationShow(req *api.Request) (api.Response, *notificationDelivery) {
	var p api.NotificationShowParams
	if err := req.DecodeParams(&p); err != nil {
		return api.Failure("", api.ErrInvalidRequest, err.Error()), nil
	}
	if p.Title == nil {
		return api.Failure("", api.ErrInvalidRequest, "notification title must be a string"), nil
	}
	position := ""
	if p.Position != nil {
		position = *p.Position
		switch position {
		case "top-left", "top-right", "bottom-left", "bottom-right":
		default:
			return api.Failure("", api.ErrInvalidRequest, "invalid notification position"), nil
		}
	}
	title := notificationText(*p.Title, 80)
	if title == "" {
		return api.Failure(req.ID, "invalid_params", "notification title is empty"), nil
	}
	body := ""
	if p.Body != nil {
		body = notificationText(*p.Body, 240)
	}
	result := api.NotificationShowResult{Type: "notification_show", Reason: "disabled"}
	if s.cfg.ToastDelivery() == config.ToastOff {
		return api.Success(req.ID, result), nil
	}
	if s.cfg.ToastDelivery() == config.ToastIKESU && s.app.NotificationBusy() {
		result.Reason = "busy"
		return api.Success(req.ID, result), nil
	}
	// A notification still being written counts as the last one shown.
	if s.apiNotificationInFlight.Load() || time.Since(s.lastAPINotification) < apiNotificationInterval {
		result.Reason = "rate_limited"
		return api.Success(req.ID, result), nil
	}
	s.mu.Lock()
	foreground := s.client
	s.mu.Unlock()
	if (s.cfg.ToastDelivery() == config.ToastTerminal || s.cfg.ToastDelivery() == config.ToastSystem) && foreground == nil {
		result.Reason = "no_foreground_client"
		return api.Success(req.ID, result), nil
	}
	delivery := &notificationDelivery{client: foreground, title: title, body: body, position: position, ikesu: s.cfg.ToastDelivery() == config.ToastIKESU}
	if s.cfg.ToastDelivery() == config.ToastTerminal {
		if sequence := foreground.terminal.NotificationBytes(title, body); sequence != "" {
			delivery.messages = append(delivery.messages, clientMsg{Type: "output", Data: encode64([]byte(sequence))})
		}
	}
	kind := "info"
	switch p.Sound {
	case "done":
		kind = "finished"
	case "request":
		kind = "needs_attention"
	}
	if kind != "info" || s.cfg.ToastDelivery() == config.ToastSystem {
		c := foreground
		if c != nil && c.available < endpoint.NotificationGeneration {
			unsupported := api.Failure(req.ID, "endpoint_action_unsupported", "notification delivery requires endpoint generation 4")
			if len(delivery.messages) == 0 {
				return unsupported, nil
			}
			delivery.unsupported = &unsupported
		} else if c != nil {
			n := endpoint.Notification{Title: title, Body: body, Kind: kind, SystemToast: s.cfg.ToastDelivery() == config.ToastSystem}
			delivery.messages = append(delivery.messages, clientMsg{Type: "notify", Notification: &n})
		}
	}
	s.apiNotificationInFlight.Store(true)
	return api.Response{}, delivery
}

// writeNotification sends the delivery's messages in order. It waits for the
// client, so the API path calls it outside the app loop. A failed write
// detaches the client and answers no_foreground_client.
func (s *Server) writeNotification(req *api.Request, delivery *notificationDelivery) *api.Response {
	for _, m := range delivery.messages {
		if err := delivery.client.send(m); err != nil {
			s.dropConn(delivery.client)
			failed := api.Success(req.ID, api.NotificationShowResult{Type: "notification_show", Reason: "no_foreground_client"})
			return &failed
		}
	}
	if delivery.unsupported != nil {
		return delivery.unsupported
	}
	return nil
}

// finishNotificationShow runs on the app loop after the writes succeeded.
func (s *Server) finishNotificationShow(req *api.Request, delivery *notificationDelivery) api.Response {
	if delivery.ikesu {
		s.app.ShowNotification(delivery.title, delivery.body, delivery.position)
	}
	s.lastAPINotification = time.Now()
	return api.Success(req.ID, api.NotificationShowResult{Type: "notification_show", Shown: true, Reason: "shown"})
}

package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"uppies/internal/alert"
	"uppies/internal/store"
)

// testAlertDeadline bounds the wait when the admin sends a test alert.
const testAlertDeadline = 15 * time.Second

var errAlertDestinationChanged = errors.New("the webhook destination changed")

// alertsPage is the data of alerts.html: the install's alert channels.
type alertsPage struct {
	Chrome       chrome
	Channels     []store.AlertChannel
	ChannelKinds []string
	// FormChannel holds the alert channel being added or having its webhook body edited.
	FormChannel store.AlertChannel
	Problems    map[string]string
	// Notice reports the result of the last action, such as a test alert.
	Notice       string
	NoticeFailed bool
}

func (s *Server) alertsPage(r *http.Request) (alertsPage, error) {
	page := alertsPage{
		Chrome: s.adminChrome(r, "alerts"), ChannelKinds: store.AlertChannelKinds,
		FormChannel: store.AlertChannel{Kind: "webhook"},
	}
	var err error
	page.Channels, err = s.store.AlertChannels(r.Context())
	return page, err
}

func (s *Server) handleAlerts(w http.ResponseWriter, r *http.Request) {
	page, err := s.alertsPage(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if id := r.URL.Query().Get("edit_body"); id != "" && page.Chrome.Role != store.RoleViewer {
		channel, err := findAlertChannel(id, page.Channels)
		if err != nil || channel.Kind != "webhook" {
			s.fail(w, r, store.ErrNotFound)
			return
		}
		page.FormChannel = channel
		w.Header().Set("Cache-Control", "no-store")
	}
	s.render(w, r, http.StatusOK, "alerts.html", page)
}

func (s *Server) handleCreateChannel(w http.ResponseWriter, r *http.Request) {
	page, err := s.alertsPage(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, err)
		return
	}
	channel := store.AlertChannel{
		Kind: r.PostForm.Get("kind"), URL: strings.TrimSpace(r.PostForm.Get("url")),
		WebhookBody: strings.TrimSpace(r.PostForm.Get("webhook_body")),
	}
	problems := make(map[string]string)
	if !slices.Contains(store.AlertChannelKinds, channel.Kind) {
		problems["kind"] = "choose a channel type."
	}
	validate := alert.ValidateURL
	if channel.Kind == "email" {
		validate = alert.ValidateEmail
	}
	if len(channel.URL) > 2048 {
		problems["url"] = "use up to 2,048 bytes for the url or email address."
	} else if err := validate(channel.URL); err != nil {
		problems["url"] = err.Error() + "."
	}
	if channel.Kind != "webhook" && channel.WebhookBody != "" {
		problems["webhook_body"] = "choose webhook as the channel type or clear the webhook body."
	} else if err := alert.ValidateWebhookBody(channel.WebhookBody); err != nil {
		problems["webhook_body"] = err.Error() + "."
	}
	if len(problems) > 0 {
		page.FormChannel, page.Problems = channel, problems
		w.Header().Set("Cache-Control", "no-store")
		s.render(w, r, http.StatusUnprocessableEntity, "alerts.html", page)
		return
	}
	if _, err := s.store.CreateAlertChannel(r.Context(), channel, s.now().UnixMilli()); err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, rolePath(r, "/alerts"), http.StatusSeeOther)
}

func (s *Server) handleUpdateWebhookBody(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, err)
		return
	}
	page, err := s.alertsPage(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	channel, err := findAlertChannel(r.PathValue("channel"), page.Channels)
	if err != nil || channel.Kind != "webhook" {
		s.fail(w, r, store.ErrNotFound)
		return
	}
	showConflict := func() {
		page.Notice = "the webhook destination changed. reopen its body editor to review the address."
		page.NoticeFailed = true
		s.render(w, r, http.StatusConflict, "alerts.html", page)
	}
	expectedURL := r.PostForm.Get("url")
	if expectedURL != channel.URL {
		showConflict()
		return
	}
	channel.WebhookBody = strings.TrimSpace(r.PostForm.Get("webhook_body"))
	if err := alert.ValidateWebhookBody(channel.WebhookBody); err != nil {
		page.FormChannel = channel
		page.Problems = map[string]string{"webhook_body": err.Error() + "."}
		w.Header().Set("Cache-Control", "no-store")
		s.render(w, r, http.StatusUnprocessableEntity, "alerts.html", page)
		return
	}
	err = s.store.EditAlertChannel(r.Context(), channel.ID, func(current *store.AlertChannel) error {
		if current.Kind != "webhook" {
			return store.ErrNotFound
		}
		if current.URL != expectedURL {
			return errAlertDestinationChanged
		}
		current.WebhookBody = channel.WebhookBody
		return nil
	})
	if errors.Is(err, errAlertDestinationChanged) {
		showConflict()
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, rolePath(r, "/alerts"), http.StatusSeeOther)
}

func findAlertChannel(id string, channels []store.AlertChannel) (store.AlertChannel, error) {
	channelID, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return store.AlertChannel{}, store.ErrNotFound
	}
	for _, c := range channels {
		if c.ID == channelID {
			return c, nil
		}
	}
	return store.AlertChannel{}, store.ErrNotFound
}

func (s *Server) handleDeleteChannel(w http.ResponseWriter, r *http.Request) {
	page, err := s.alertsPage(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	channel, err := findAlertChannel(r.PathValue("channel"), page.Channels)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.store.DeleteAlertChannel(r.Context(), channel.ID); err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, rolePath(r, "/alerts"), http.StatusSeeOther)
}

func (s *Server) handleTestChannel(w http.ResponseWriter, r *http.Request) {
	page, err := s.alertsPage(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	channel, err := findAlertChannel(r.PathValue("channel"), page.Channels)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), testAlertDeadline)
	defer cancel()
	event := alert.Event{
		Project: "test", Monitor: "test monitor", Target: "https://example.com",
		Down: true, Error: "this is a test alert from uppies", At: s.now(),
	}
	status := http.StatusOK
	page.Notice = "the test alert was sent."
	if err := alert.Deliver(ctx, s.mailer, channel, event, time.Second); err != nil {
		status = http.StatusBadGateway
		page.NoticeFailed = true
		page.Notice = "could not send the test alert. " + err.Error() + "."
	}
	s.render(w, r, status, "alerts.html", page)
}

package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github-webhook/internal/cache"
	"github-webhook/internal/config"
	"github-webhook/internal/db"
	"github-webhook/internal/models"
	"github-webhook/internal/utils"

	"github.com/AshokShau/gotdbot"
	"github.com/google/go-github/v94/github"
)

type WebhookServer struct {
	deliveryMu      sync.Mutex
	deliveries      map[string]deliveryEntry
	blockedChats    sync.Map
	lastUnsupported time.Time
	lastMalformed   time.Time
	Config          *config.Config
	DB              *db.DB
	Bot             *gotdbot.Client
	ClientFactory   *ClientFactory
	ContextCache    *cache.Cache[string, models.MessageContext]  // Key: "chat_id:message_id"
	ActionCache     *cache.Cache[string, models.PRActionContext] // Key: UUID
	AdminCache      *cache.Cache[int64, []int64]
}

func NewWebhookServer(cfg *config.Config, database *db.DB, bot *gotdbot.Client, factory *ClientFactory, ctxCache *cache.Cache[string, models.MessageContext], actionCache *cache.Cache[string, models.PRActionContext], adminCache *cache.Cache[int64, []int64]) *WebhookServer {
	return &WebhookServer{
		Config:        cfg,
		DB:            database,
		Bot:           bot,
		ClientFactory: factory,
		ContextCache:  ctxCache,
		ActionCache:   actionCache,
		AdminCache:    adminCache,
	}
}

// Handler validates before processing and acknowledges only completed delivery.
// Successful delivery IDs are remembered per destination for 24 hours.
func (s *WebhookServer) Handler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "Use POST for webhook deliveries.", http.StatusMethodNotAllowed)
		return
	}
	token := strings.TrimPrefix(r.URL.Path, "/webhook/")
	decrypted, err := utils.Decrypt(token, s.Config.EncryptionKey)
	if err != nil {
		http.Error(w, "Invalid webhook token.", http.StatusUnauthorized)
		return
	}
	parts := strings.Split(decrypted, ":")
	chatID, err := strconv.ParseInt(parts[0], 10, 64)
	var topicID int64
	if len(parts) > 2 || err != nil || chatID == 0 {
		http.Error(w, "Invalid webhook destination.", http.StatusUnauthorized)
		return
	}
	if len(parts) == 2 {
		topicID, err = strconv.ParseInt(parts[1], 10, 32)
		if err != nil || topicID < 0 {
			http.Error(w, "Invalid webhook topic.", http.StatusUnauthorized)
			return
		}
	}
	mediaType, _, mediaErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaErr != nil || (mediaType != "application/json" && mediaType != "application/x-www-form-urlencoded") {
		http.Error(w, "Use JSON or form-encoded webhook payloads.", http.StatusUnsupportedMediaType)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 25<<20)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			http.Error(w, "Webhook payload is too large.", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "Could not read the webhook payload.", http.StatusBadRequest)
		}
		return
	}
	signature := r.Header.Get(github.SHA256SignatureHeader)
	if signature == "" {
		signature = r.Header.Get(github.SHA1SignatureHeader)
	}
	err = github.ValidateSignature(signature, body, []byte(s.Config.GitHubWebhookSecret))
	if err != nil {
		reason := "invalid_signature"
		recovery := "The webhook signature header is malformed. Check that your proxy forwards GitHub's original signing headers."
		switch err.Error() {
		case "missing signature":
			reason = "missing_signature"
			recovery = "No webhook signature was received. Set the GitHub webhook Secret to the running bot's GITHUB_WEBHOOK_SECRET and ensure your proxy forwards X-Hub-Signature-256."
		case "payload signature check failed":
			reason = "signature_mismatch"
			recovery = "Webhook signature mismatch. Set the GitHub webhook Secret to the running bot's GITHUB_WEBHOOK_SECRET and ensure your proxy preserves the original request body."
		}
		s.logMalformed(fmt.Sprintf("Webhook rejected reason=%s response_status=401 chat_id=%d topic_id=%d delivery_id=%q: %s", reason, chatID, topicID, utils.Clip(github.DeliveryID(r), 100), recovery), nil)
		http.Error(w, recovery, http.StatusUnauthorized)
		return
	}
	payloadBytes, err := github.ValidatePayloadFromBody(mediaType, bytes.NewReader(body), "", nil)
	if err != nil {
		s.logMalformed("Invalid webhook body encoding response_status=400", err)
		http.Error(w, "Invalid webhook body encoding. Use application/json or a form with a valid payload field.", http.StatusBadRequest)
		return
	}
	var raw map[string]json.RawMessage
	if jsonErr := json.Unmarshal(payloadBytes, &raw); jsonErr != nil || raw == nil {
		s.logMalformed("Decode webhook JSON", jsonErr)
		http.Error(w, "Expected a JSON webhook object.", http.StatusBadRequest)
		return
	}
	eventType := github.WebHookType(r)
	if eventType == "" {
		http.Error(w, "Missing webhook event type.", http.StatusBadRequest)
		return
	}
	if _, ok := eventSpecs[eventType]; !ok {
		s.logUnsupported(eventType)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var action string
	_ = json.Unmarshal(raw["action"], &action)
	event, err := github.ParseWebHook(eventType, payloadBytes)
	if err != nil {
		s.logMalformed("Parse webhook "+eventType, err)
		http.Error(w, "Invalid webhook payload.", http.StatusBadRequest)
		return
	}
	if !knownAction(eventType, action) {
		s.logUnsupported(eventType + ":unsupported_action")
	}
	// Resource-bearing events need their primary object. Optional subfields may be absent.
	if resource := eventSpecs[eventType].resource; resource != "" {
		if v, ok := raw[resource]; !ok || string(v) == "null" {
			s.logMalformed("Missing webhook resource for "+eventType, nil)
			http.Error(w, "Missing webhook resource.", http.StatusBadRequest)
			return
		}
	}
	hookID, _ := strconv.ParseInt(r.Header.Get("X-GitHub-Hook-ID"), 10, 64)
	deliveryID := r.Header.Get("X-GitHub-Delivery")
	deliveryLogger := s.Bot.Logger.With("event", eventType, "chat_id", chatID, "topic_id", topicID, "hook_id", hookID, "delivery_id", fmt.Sprintf("%q", utils.Clip(deliveryID, 100)))
	s.handleLinkMaintenance(r.Context(), event, chatID, hookID)
	if release, ok := event.(*github.ReleaseEvent); ok && redundantReleaseAction(release) {
		deliveryLogger.Info("Webhook skipped: release publication is notified by the published action", "action", action, "result", "filtered")
		w.Header().Set("X-Webhook-Result", "filtered")
		_, _ = fmt.Fprintln(w, "Release action skipped: publication notifications use the published action.")
		return
	}
	if reason := notificationFilterReason(event); reason != "" {
		deliveryLogger.Debug("Webhook skipped", "reason", reason, "result", "filtered")
		w.Header().Set("X-Webhook-Result", "filtered")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if s.chatBlocked(chatID) {
		w.Header().Set("X-Webhook-Result", "blocked")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	key := fmt.Sprintf("%d:%d:%d:%s", chatID, topicID, hookID, deliveryID)
	if deliveryID != "" {
		state := s.beginDelivery(key)
		if state == deliveryDone {
			deliveryLogger.Info("Webhook skipped: notification already sent", "result", "duplicate")
			w.Header().Set("X-Webhook-Result", "duplicate")
			_, _ = fmt.Fprintln(w, "Duplicate delivery: this notification was already sent.")
			return
		}
		if state == deliveryBusy {
			deliveryLogger.Info("Webhook already processing", "result", "busy")
			w.Header().Set("X-Webhook-Result", "busy")
			http.Error(w, "Delivery is already processing. Retry later.", http.StatusServiceUnavailable)
			return
		}
	}
	starKey := starCooldownKey(event, chatID, int32(topicID))
	if starKey != "" {
		switch s.beginStar(starKey) {
		case deliveryDone:
			if deliveryID != "" {
				s.finishDelivery(key, true)
			}
			w.Header().Set("X-Webhook-Result", "suppressed")
			w.WriteHeader(http.StatusNoContent)
			return
		case deliveryBusy:
			if deliveryID != "" {
				s.finishDelivery(key, false)
			}
			w.Header().Set("X-Webhook-Result", "busy")
			http.Error(w, "Star notification is already processing. Retry later.", http.StatusServiceUnavailable)
			return
		}
	}
	deliveryLogger.Info("Webhook processing started")
	sentMsg, err := s.processEvent(event, eventType, payloadBytes, chatID, int32(topicID))
	if err == nil && sentMsg == nil {
		err = errors.New("webhook processing completed without a sent message")
	}
	if starKey != "" {
		s.finishStar(starKey, err == nil)
	}
	if deliveryID != "" {
		s.finishDelivery(key, err == nil)
	}
	if err != nil {
		if userBlocked(err) {
			s.blockedChats.Store(chatID, time.Now().Add(15*time.Minute))
			deliveryLogger.Warn("Telegram chat blocked the bot; notifications paused for 15 minutes")
			w.Header().Set("X-Webhook-Result", "blocked")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		deliveryLogger.Warnf("Webhook processing failed: %s", utils.ErrorDetails(err))
		w.Header().Set("X-Webhook-Result", "failed")
		http.Error(w, "Webhook processing failed. Redeliver this event after resolving the delivery problem.", http.StatusBadGateway)
		return
	}
	deliveryLogger.Info("Webhook notification sent", "result", "sent", "message_id", sentMsg.Id, "telegram_chat_id", sentMsg.ChatId)
	w.Header().Set("X-Webhook-Result", "sent")
	_, _ = fmt.Fprintf(w, "Notification sent to Telegram chat %d, topic %d (message %d).\n", sentMsg.ChatId, topicID, sentMsg.Id)
}

func starCooldownKey(event any, chatID int64, topicID int32) string {
	star, ok := event.(*github.StarEvent)
	if !ok || (star.GetAction() != "created" && star.GetAction() != "deleted") || star.GetRepo().GetID() == 0 || star.GetSender().GetID() == 0 {
		return ""
	}
	return fmt.Sprintf("%d:%d:%d:%d", chatID, topicID, star.GetRepo().GetID(), star.GetSender().GetID())
}

func (s *WebhookServer) chatBlocked(chatID int64) bool {
	value, ok := s.blockedChats.Load(chatID)
	if !ok {
		return false
	}
	until := value.(time.Time)
	if time.Now().Before(until) {
		return true
	}
	s.blockedChats.CompareAndDelete(chatID, value)
	return false
}

func (s *WebhookServer) ClearBlockedChat(chatID int64) {
	s.blockedChats.Delete(chatID)
}

func (s *WebhookServer) HandleChatMember(c *gotdbot.Client, update *gotdbot.UpdateChatMember) error {
	if update == nil || update.ChatId == 0 {
		return nil
	}
	memberID := int64(0)
	if update.NewChatMember != nil {
		switch member := update.NewChatMember.MemberId.(type) {
		case *gotdbot.MessageSenderUser:
			if member != nil {
				memberID = member.UserId
			}
		case gotdbot.MessageSenderUser:
			memberID = member.UserId
		}
	}
	if s.AdminCache != nil {
		if memberID == 0 || update.NewChatMember == nil || update.NewChatMember.Status == nil {
			s.AdminCache.Delete(update.ChatId)
		} else {
			isAdmin := false
			switch update.NewChatMember.Status.(type) {
			case *gotdbot.ChatMemberStatusAdministrator, *gotdbot.ChatMemberStatusCreator:
				isAdmin = true
			case *gotdbot.ChatMemberStatusMember, *gotdbot.ChatMemberStatusLeft, *gotdbot.ChatMemberStatusBanned, *gotdbot.ChatMemberStatusRestricted:
			default:
				s.AdminCache.Delete(update.ChatId)
				return nil
			}
			s.AdminCache.UpdateIfPresent(update.ChatId, func(admins []int64) []int64 {
				if isAdmin {
					if !slices.Contains(admins, memberID) {
						return append(slices.Clone(admins), memberID)
					}
					return admins
				}
				return slices.DeleteFunc(slices.Clone(admins), func(id int64) bool { return id == memberID })
			})
		}
	}
	if c == nil || c.Me() == nil || update.NewChatMember == nil || memberID != c.Me().Id || update.NewChatMember.Status == nil {
		return nil
	}
	switch status := update.NewChatMember.Status.(type) {
	case *gotdbot.ChatMemberStatusLeft, *gotdbot.ChatMemberStatusBanned:
		s.blockedChats.Store(update.ChatId, time.Now().Add(time.Hour))
	case *gotdbot.ChatMemberStatusMember, *gotdbot.ChatMemberStatusAdministrator, *gotdbot.ChatMemberStatusCreator:
		s.ClearBlockedChat(update.ChatId)
	case *gotdbot.ChatMemberStatusRestricted:
		if status.IsMember {
			s.ClearBlockedChat(update.ChatId)
		} else {
			s.blockedChats.Store(update.ChatId, time.Now().Add(time.Hour))
		}
	}
	return nil
}

func userBlocked(err error) bool {
	telegramError, ok := errors.AsType[*gotdbot.Error](err)
	return ok && telegramError.Code == http.StatusBadRequest && strings.Contains(telegramError.Message, "USER_IS_BLOCKED")
}

const (
	deliveryNew = iota
	deliveryBusy
	deliveryDone
)

type deliveryEntry struct {
	done    bool
	expires time.Time
}

func (s *WebhookServer) beginDelivery(key string) int {
	return s.beginEntry(key, 24*time.Hour)
}

func (s *WebhookServer) beginStar(key string) int {
	return s.beginEntry("star:"+key, 10*time.Minute)
}

func (s *WebhookServer) beginEntry(key string, ttl time.Duration) int {
	s.deliveryMu.Lock()
	defer s.deliveryMu.Unlock()
	if s.deliveries == nil {
		s.deliveries = map[string]deliveryEntry{}
	}
	now := time.Now()
	for k, v := range s.deliveries {
		if now.After(v.expires) {
			delete(s.deliveries, k)
		}
	}
	if v, ok := s.deliveries[key]; ok {
		if v.done {
			return deliveryDone
		}
		return deliveryBusy
	}
	// Bound memory; eviction permits a retry to notify again under extreme load.
	if len(s.deliveries) >= 10000 {
		for k, v := range s.deliveries {
			if v.done {
				delete(s.deliveries, k)
				break
			}
		}
	}
	if len(s.deliveries) >= 10000 {
		return deliveryBusy
	}
	s.deliveries[key] = deliveryEntry{expires: now.Add(ttl)}
	return deliveryNew
}
func (s *WebhookServer) finishDelivery(key string, success bool) {
	s.finishEntry(key, success, 24*time.Hour)
}

func (s *WebhookServer) finishStar(key string, success bool) {
	s.finishEntry("star:"+key, success, 10*time.Minute)
}

func (s *WebhookServer) finishEntry(key string, success bool, ttl time.Duration) {
	s.deliveryMu.Lock()
	defer s.deliveryMu.Unlock()
	if !success {
		delete(s.deliveries, key)
		return
	}
	s.deliveries[key] = deliveryEntry{done: true, expires: time.Now().Add(ttl)}
}
func (s *WebhookServer) logUnsupported(name string) {
	s.deliveryMu.Lock()
	defer s.deliveryMu.Unlock()
	if time.Since(s.lastUnsupported) < time.Minute {
		return
	}
	s.lastUnsupported = time.Now()
	// Header values are untrusted; quote and bound them to prevent log injection.
	s.Bot.Logger.Warnf("unsupported_webhook_event=%q", utils.Clip(name, 80))
}

func (s *WebhookServer) logMalformed(stage string, err error) {
	s.deliveryMu.Lock()
	if time.Since(s.lastMalformed) < time.Minute {
		s.deliveryMu.Unlock()
		return
	}
	s.lastMalformed = time.Now()
	s.deliveryMu.Unlock()
	if err != nil {
		stage += ": " + utils.ErrorDetails(err)
	}
	s.Bot.Logger.Warnf("%s", stage)
}

func (s *WebhookServer) processEvent(event any, eventType string, payloadBytes []byte, chatID int64, topicID int32) (*gotdbot.Message, error) {
	msg, markup := formatEvent(eventType, payloadBytes)

	if msg == nil {
		return nil, fmt.Errorf("event has no formatter")
	}

	opts := &gotdbot.SendMessageOpts{}

	if topicID != 0 {
		opts.TopicId = &gotdbot.MessageTopicForum{ForumTopicId: topicID}
	}

	if markup != nil {
		opts.ReplyMarkup = markup
	}

	if s.Bot == nil {
		return nil, fmt.Errorf("Telegram client is unavailable")
	}
	sentMsg, err := s.Bot.SendRichMessage(chatID, msg, opts)
	if fallback := imageLinkFallback(msg, err); fallback != nil {
		s.Bot.Logger.Info("Webhook image could not be loaded; retrying with image links")
		sentMsg, err = s.Bot.SendRichMessage(chatID, fallback, opts)
	}
	if err != nil {
		return nil, err
	}
	if sentMsg == nil || sentMsg.Id == 0 {
		return nil, fmt.Errorf("Telegram did not return a sent message")
	}

	if s.ContextCache != nil {
		if ctx, ok := messageContext(event); ok {
			s.ContextCache.Set(fmt.Sprintf("%d:%d", chatID, sentMsg.Id), ctx, 48*time.Hour)
		}
	}
	return sentMsg, nil
}

func (s *WebhookServer) handleLinkMaintenance(ctx context.Context, event any, chatID, hookID int64) {
	if s.DB == nil {
		return
	}
	switch e := event.(type) {
	case *github.MetaEvent:
		if e.GetAction() != "deleted" {
			return
		}
		deletedHookID := e.GetHookID()
		if deletedHookID == 0 {
			deletedHookID = hookID
		}
		if deletedHookID == 0 {
			s.Bot.Logger.Warnf("repository_link_removal_failed chat_id=%d: deleted webhook ID is missing", chatID)
			return
		}
		if err := s.DB.RemoveRepoLinkByWebhookID(ctx, chatID, deletedHookID); err != nil {
			s.Bot.Logger.Warnf("repository_link_removal_failed chat_id=%d hook_id=%d: %s", chatID, deletedHookID, utils.ErrorDetails(err))
			return
		}
		s.Bot.Logger.Infof("repository_link_removed chat_id=%d hook_id=%d", chatID, deletedHookID)
	case *github.RepositoryEvent:
		switch e.GetAction() {
		case "renamed", "transferred":
			if hookID == 0 {
				return
			}
			newName := e.GetRepo().GetFullName()
			if newName == "" {
				return
			}
			if err := s.DB.UpdateRepoLinkName(ctx, chatID, hookID, newName); err != nil {
				s.Bot.Logger.Warnf("repository_link_rename_failed chat_id=%d hook_id=%d action=%s: %s", chatID, hookID, e.GetAction(), utils.ErrorDetails(err))
				return
			}
			s.Bot.Logger.Infof("repository_link_updated chat_id=%d hook_id=%d action=%s repo=%s", chatID, hookID, e.GetAction(), newName)
		case "deleted":
			var err error
			if hookID != 0 {
				err = s.DB.RemoveRepoLinkByWebhookID(ctx, chatID, hookID)
			} else if fullName := e.GetRepo().GetFullName(); fullName != "" {
				err = s.DB.RemoveRepoLink(ctx, chatID, fullName)
			} else {
				return
			}
			if err != nil {
				s.Bot.Logger.Warnf("repository_link_removal_failed chat_id=%d hook_id=%d: %s", chatID, hookID, utils.ErrorDetails(err))
				return
			}
			s.Bot.Logger.Infof("repository_link_removed chat_id=%d hook_id=%d action=deleted", chatID, hookID)
		}
	}
}

func imageLinkFallback(message *gotdbot.InputRichMessage, err error) *gotdbot.InputRichMessage {
	telegramError, ok := errors.AsType[*gotdbot.Error](err)
	if !ok || telegramError.Code != 400 || !strings.HasPrefix(telegramError.Message, "RICH_MESSAGE_PHOTO_") {
		return nil
	}
	source, ok := message.Source.(*gotdbot.RichMessageSourceMarkdown)
	if !ok {
		return nil
	}
	text := utils.GitHubMarkdownImageLinks(source.Text)
	if text == source.Text {
		return nil
	}
	fallback, fallbackSource := *message, *source
	fallbackSource.Text = text
	fallback.Source = &fallbackSource
	return &fallback
}

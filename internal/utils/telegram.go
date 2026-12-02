package utils

import (
	"fmt"
	"slices"
	"time"

	"github-webhook/internal/cache"

	"github.com/AshokShau/gotdbot"
)

const AdminCacheTTL = 30 * time.Minute

func LoadChatAdministratorIDs(b *gotdbot.Client, chatID int64) ([]int64, error) {
	admins, err := b.SearchChatMembers(chatID, 100, "", &gotdbot.SearchChatMembersOpts{
		Filter: &gotdbot.ChatMembersFilterAdministrators{},
	})
	if err != nil {
		return nil, err
	}
	if admins == nil {
		return nil, fmt.Errorf("missing administrator list for chat %d", chatID)
	}
	ids := make([]int64, 0, len(admins.Members))
	for _, admin := range admins.Members {
		user, ok := admin.MemberId.(*gotdbot.MessageSenderUser)
		if !ok || user == nil || user.UserId == 0 {
			return nil, fmt.Errorf("invalid administrator entry for chat %d", chatID)
		}
		ids = append(ids, user.UserId)
	}
	return ids, nil
}

func IsAdmin(b *gotdbot.Client, chatID int64, userID int64, adminCache *cache.Cache[int64, []int64]) bool {
	adminIDs, err := adminCache.GetOrLoad(chatID, AdminCacheTTL, func() ([]int64, error) {
		return LoadChatAdministratorIDs(b, chatID)
	})
	if err != nil {
		b.Logger.Warnf("Read Telegram administrators: %s", ErrorDetails(err))
		return false
	}
	return slices.Contains(adminIDs, userID)
}

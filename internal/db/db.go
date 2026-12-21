package db

import (
	"context"
	"errors"
	"strings"
	"time"

	"github-webhook/internal/cache"
	"github-webhook/internal/config"
	"github-webhook/internal/models"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type DB struct {
	Client   *mongo.Client
	Database *mongo.Database
	Users    *mongo.Collection
	Chats    *mongo.Collection

	ChatReposCache *cache.Cache[int64, []models.RepoLink]
}

func Connect(cfg *config.Config) (*DB, error) {
	clientOpts := options.Client().ApplyURI(cfg.MongoDBURI)
	client, err := mongo.Connect(clientOpts)
	if err != nil {
		return nil, err
	}

	db := client.Database(cfg.DatabaseName)

	d := &DB{
		Client:         client,
		Database:       db,
		Users:          db.Collection("users"),
		Chats:          db.Collection("chats"),
		ChatReposCache: cache.New[int64, []models.RepoLink](),
	}

	if err := d.createIndexes(); err != nil {
		return nil, err
	}

	return d, nil
}

func (d *DB) createIndexes() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	_, err := d.Chats.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{{Key: "links.repo_full_name", Value: 1}},
	})

	if err != nil {
		return err
	}

	return nil
}

type BotStats struct {
	TotalUsers     int64
	ConnectedUsers int64
	TotalChats     int64
	PrivateChats   int64
	GroupChats     int64
	Supergroups    int64
	Channels       int64
	OtherChats     int64
	ActiveChats    int64
	TotalLinks     int64
	UniqueRepos    int64
}

func (d *DB) GetBotStats(ctx context.Context) (*BotStats, error) {
	stats := &BotStats{}

	totalUsers, err := d.Users.CountDocuments(ctx, bson.M{})
	if err != nil {
		return nil, err
	}
	stats.TotalUsers = totalUsers

	connectedUsers, err := d.Users.CountDocuments(ctx, bson.M{
		"encrypted_oauth_token": bson.M{"$exists": true, "$ne": ""},
	})
	if err != nil {
		return nil, err
	}
	stats.ConnectedUsers = connectedUsers

	cursor, err := d.Chats.Find(ctx, bson.M{}, options.Find().SetProjection(bson.M{
		"chat_type":          1,
		"links.repo_full_name": 1,
	}))
	if err != nil {
		return nil, err
	}
	defer func() { _ = cursor.Close(ctx) }()

	uniqueRepos := make(map[string]struct{})
	for cursor.Next(ctx) {
		var chat struct {
			ChatType string `bson:"chat_type"`
			Links    []struct {
				RepoFullName string `bson:"repo_full_name"`
			} `bson:"links"`
		}
		if err := cursor.Decode(&chat); err != nil {
			return nil, err
		}
		stats.TotalChats++
		switch strings.ToLower(chat.ChatType) {
		case "chattypeprivate", "private":
			stats.PrivateChats++
		case "chattypebasicgroup", "group":
			stats.GroupChats++
		case "chattypesupergroup", "supergroup":
			stats.Supergroups++
		case "channel", "chattypechannel":
			stats.Channels++
		default:
			stats.OtherChats++
		}
		if len(chat.Links) > 0 {
			stats.ActiveChats++
			stats.TotalLinks += int64(len(chat.Links))
			for _, link := range chat.Links {
				if name := strings.ToLower(strings.TrimSpace(link.RepoFullName)); name != "" {
					uniqueRepos[name] = struct{}{}
				}
			}
		}
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	stats.UniqueRepos = int64(len(uniqueRepos))

	return stats, nil
}

func (d *DB) GetUserByTelegramID(ctx context.Context, telegramID int64) (*models.User, error) {
	var user models.User
	err := d.Users.FindOne(ctx, bson.M{"_id": telegramID}).Decode(&user)
	if err != nil {
		return nil, err
	}
	return &user, nil
}

func (d *DB) UpsertUser(ctx context.Context, user *models.User) error {
	opts := options.UpdateOne().SetUpsert(true)
	filter := bson.M{"_id": user.ID}
	update := bson.M{"$set": user}
	_, err := d.Users.UpdateOne(ctx, filter, update, opts)
	return err
}

func (d *DB) ClearUserToken(ctx context.Context, userID int64) error {
	filter := bson.M{"_id": userID}
	update := bson.M{"$set": bson.M{"encrypted_oauth_token": ""}}
	_, err := d.Users.UpdateOne(ctx, filter, update)
	return err
}

func (d *DB) GetChat(ctx context.Context, chatID int64) (*models.Chat, error) {
	var chat models.Chat
	err := d.Chats.FindOne(ctx, bson.M{"_id": chatID}).Decode(&chat)
	if err != nil {
		return nil, err
	}
	return &chat, nil
}

func (d *DB) UpsertChat(ctx context.Context, chat *models.Chat) error {
	opts := options.UpdateOne().SetUpsert(true)
	filter := bson.M{"_id": chat.ID}

	update := bson.M{
		"$set": bson.M{
			"title":     chat.Title,
			"chat_type": chat.ChatType,
		},
	}
	_, err := d.Chats.UpdateOne(ctx, filter, update, opts)
	return err
}

// AddRepoLink adds a repository link to a chat
func (d *DB) AddRepoLink(ctx context.Context, chatID int64, link models.RepoLink) error {
	filter := bson.M{"_id": chatID}
	_, _ = d.Chats.UpdateOne(ctx, filter, bson.M{
		"$pull": bson.M{"links": bson.M{"repo_full_name": link.RepoFullName}},
	})

	update := bson.M{
		"$push": bson.M{"links": link},
	}
	_, err := d.Chats.UpdateOne(ctx, filter, update)

	d.ChatReposCache.Delete(chatID)
	return err
}

// RemoveRepoLink removes a repository link from a chat
func (d *DB) RemoveRepoLink(ctx context.Context, chatID int64, repoFullName string) error {
	filter := bson.M{"_id": chatID}
	update := bson.M{
		"$pull": bson.M{"links": bson.M{"repo_full_name": repoFullName}},
	}
	_, err := d.Chats.UpdateOne(ctx, filter, update)

	d.ChatReposCache.Delete(chatID)
	return err
}

func (d *DB) RemoveRepoLinkByWebhookID(ctx context.Context, chatID, webhookID int64) error {
	filter := bson.M{"_id": chatID, "links.webhook_id": webhookID}
	update := bson.M{"$pull": bson.M{"links": bson.M{"webhook_id": webhookID}}}
	_, err := d.Chats.UpdateOne(ctx, filter, update)
	if err == nil {
		d.ChatReposCache.Delete(chatID)
	}
	return err
}

// GetChatLinks returns all repository links for a chat
func (d *DB) GetChatLinks(ctx context.Context, chatID int64) ([]models.RepoLink, error) {
	if cached, ok := d.ChatReposCache.Get(chatID); ok {
		return cached, nil
	}

	chat, err := d.GetChat(ctx, chatID)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return []models.RepoLink{}, nil
		}
		return nil, err
	}

	d.ChatReposCache.Set(chatID, chat.Links, 30*time.Minute)
	return chat.Links, nil
}

// GetRepoLink returns a specific repository link for a chat
func (d *DB) GetRepoLink(ctx context.Context, chatID int64, repoFullName string) (*models.RepoLink, error) {
	links, err := d.GetChatLinks(ctx, chatID)
	if err != nil {
		return nil, err
	}

	for _, link := range links {
		if strings.EqualFold(link.RepoFullName, repoFullName) {
			return &link, nil
		}
	}

	return nil, errors.New("link not found")
}

// GetChatsForRepo finds all chats subscribed to a given repository.
func (d *DB) GetChatsForRepo(ctx context.Context, repoFullName string) ([]models.Chat, error) {
	cursor, err := d.Chats.Find(ctx, bson.M{"links.repo_full_name": repoFullName})
	if err != nil {
		return nil, err
	}

	var chats []models.Chat
	if err := cursor.All(ctx, &chats); err != nil {
		return nil, err
	}

	return chats, nil
}

// UpdateRepoLinkName updates the repository name for a given webhook ID in a chat
func (d *DB) UpdateRepoLinkName(ctx context.Context, chatID int64, webhookID int64, newRepoFullName string) error {
	filter := bson.M{
		"_id":              chatID,
		"links.webhook_id": webhookID,
	}
	update := bson.M{
		"$set": bson.M{"links.$.repo_full_name": newRepoFullName},
	}

	result, err := d.Chats.UpdateOne(ctx, filter, update)
	if err != nil {
		return err
	}

	if result.MatchedCount == 0 {
		return errors.New("no matching link found to update")
	}

	if cachedLinks, ok := d.ChatReposCache.Get(chatID); ok {
		newLinks := make([]models.RepoLink, len(cachedLinks))
		copy(newLinks, cachedLinks)

		updated := false
		for i, link := range newLinks {
			if link.WebhookID == webhookID {
				newLinks[i].RepoFullName = newRepoFullName
				updated = true
				break
			}
		}

		if updated {
			d.ChatReposCache.Set(chatID, newLinks, 30*time.Minute)
		} else {
			d.ChatReposCache.Delete(chatID)
		}
	}

	return nil
}

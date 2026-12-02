package github

import (
	"context"
	"time"

	"github.com/google/go-github/v93/github"
)

type ClientFactory struct {
}

func NewClientFactory() *ClientFactory {
	return &ClientFactory{}
}

// GetUserClient returns a GitHub client authenticated as a specific User (via OAuth token)
func (f *ClientFactory) GetUserClient(_ context.Context, accessToken string) (*github.Client, error) {
	return github.NewClient(github.WithAuthToken(accessToken), github.WithTimeout(15*time.Second))
}

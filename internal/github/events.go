package github

import "slices"

type Event struct {
	Name  string
	Label string
	Short string
}

var SupportedEvents = []Event{
	{Name: "push", Label: "Code", Short: "p"},
	{Name: "issues", Label: "Issues", Short: "i"},
	{Name: "pull_request", Label: "Pull requests", Short: "pr"},
	{Name: "gollum", Label: "Wikis", Short: "g"},
	{Name: "repository", Label: "Settings", Short: "rep"},
	{Name: "meta", Label: "Webhooks and services", Short: "mt"},
	{Name: "deploy_key", Label: "Deploy keys", Short: "dk"},
	{Name: "member", Label: "Collaboration invites", Short: "m"},
	{Name: "fork", Label: "Forks", Short: "f"},
	{Name: "star", Label: "Stars", Short: "s"},
}

var WebhookMaintenanceEvents = []string{"meta", "repository"}

func IsWebhookMaintenanceEvent(event string) bool {
	return slices.Contains(WebhookMaintenanceEvents, event)
}

func WithWebhookMaintenanceEvents(events []string) []string {
	if slices.Contains(events, "*") {
		return events
	}
	result := slices.Clone(events)
	for _, event := range WebhookMaintenanceEvents {
		if !slices.Contains(result, event) {
			result = append(result, event)
		}
	}
	return result
}

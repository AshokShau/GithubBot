package commands

import (
	"context"
	"fmt"
	"html"
	"runtime"
	"strings"
	"time"

	"github-webhook/internal/db"
	"github-webhook/internal/utils"

	"github.com/AshokShau/gotdbot"
)

var botStartedAt = time.Now()

func (h *CommandHandler) BotStats(c *gotdbot.Client, m *gotdbot.Message) error {
	if h.Config == nil || h.Config.OwnerID == 0 || m.SenderID() != h.Config.OwnerID {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	stats, err := h.DB.GetBotStats(ctx)
	if err != nil {
		c.Logger.Warnf("Failed to load bot statistics: %s", utils.ErrorDetails(err))
		_, _ = m.ReplyText(c, utils.OperationError("Failed to load bot statistics", err), nil)
		return nil
	}

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)

	_, err = m.ReplyRichMessageHTML(c, formatBotStatsHTML(stats, h.Config.DatabaseName, time.Since(botStartedAt), mem), nil)
	return err
}

func formatBotStatsHTML(stats *db.BotStats, dbName string, uptime time.Duration, mem runtime.MemStats) string {
	disconnected := max(stats.TotalUsers-stats.ConnectedUsers, 0)
	avgLinks := "0.0"
	if stats.ActiveChats > 0 {
		avgLinks = fmt.Sprintf("%.1f", float64(stats.TotalLinks)/float64(stats.ActiveChats))
	}

	var b strings.Builder
	b.WriteString("<h3>Bot Statistics</h3>")
	fmt.Fprintf(&b, "<p>Snapshot generated at <code>%s</code></p>", time.Now().UTC().Format("2006-01-02 15:04:05 UTC"))

	b.WriteString("<h4>Overview</h4>")
	b.WriteString("<table>")
	b.WriteString(`<thead><tr><th>Metric</th><th align="right">Value</th></tr></thead>`)
	b.WriteString("<tbody>")
	writeStatRow(&b, "Total users", fmt.Sprintf("%d", stats.TotalUsers))
	writeStatRow(&b, "Connected GitHub", fmt.Sprintf("%d", stats.ConnectedUsers))
	writeStatRow(&b, "Disconnected users", fmt.Sprintf("%d", disconnected))
	writeStatRow(&b, "Total chats", fmt.Sprintf("%d", stats.TotalChats))
	writeStatRow(&b, "Active chats (linked)", fmt.Sprintf("%d", stats.ActiveChats))
	writeStatRow(&b, "Total repo links", fmt.Sprintf("%d", stats.TotalLinks))
	writeStatRow(&b, "Unique repositories", fmt.Sprintf("%d", stats.UniqueRepos))
	writeStatRow(&b, "Avg links / active chat", avgLinks)
	b.WriteString("</tbody></table>")

	b.WriteString("<h4>Chats by Type</h4>")
	b.WriteString("<table>")
	b.WriteString(`<thead><tr><th>Type</th><th align="right">Count</th></tr></thead>`)
	b.WriteString("<tbody>")
	writeStatRow(&b, "Private", fmt.Sprintf("%d", stats.PrivateChats))
	writeStatRow(&b, "Supergroups", fmt.Sprintf("%d", stats.Supergroups))
	writeStatRow(&b, "Groups", fmt.Sprintf("%d", stats.GroupChats))
	writeStatRow(&b, "Channels", fmt.Sprintf("%d", stats.Channels))
	if stats.OtherChats > 0 {
		writeStatRow(&b, "Other", fmt.Sprintf("%d", stats.OtherChats))
	}
	b.WriteString("</tbody></table>")

	b.WriteString("<details><summary>Runtime</summary>")
	b.WriteString("<table>")
	b.WriteString(`<thead><tr><th>Property</th><th align="right">Value</th></tr></thead>`)
	b.WriteString("<tbody>")
	writeStatRow(&b, "Uptime", formatUptime(uptime))
	writeStatRow(&b, "Go version", runtime.Version())
	writeStatRow(&b, "Goroutines", fmt.Sprintf("%d", runtime.NumGoroutine()))
	writeStatRow(&b, "Heap alloc", formatBytes(mem.Alloc))
	writeStatRow(&b, "System memory", formatBytes(mem.Sys))
	writeStatRow(&b, "Database", dbName)
	b.WriteString("</tbody></table></details>")

	return b.String()
}

func writeStatRow(b *strings.Builder, label, value string) {
	fmt.Fprintf(b, `<tr><td>%s</td><td align="right"><code>%s</code></td></tr>`, html.EscapeString(label), html.EscapeString(value))
}

func formatUptime(d time.Duration) string {
	d = d.Round(time.Second)
	days := d / (24 * time.Hour)
	d %= 24 * time.Hour
	hours := d / time.Hour
	d %= time.Hour
	minutes := d / time.Minute
	seconds := (d % time.Minute) / time.Second
	if days > 0 {
		return fmt.Sprintf("%dd %dh %dm %ds", days, hours, minutes, seconds)
	}
	if hours > 0 {
		return fmt.Sprintf("%dh %dm %ds", hours, minutes, seconds)
	}
	if minutes > 0 {
		return fmt.Sprintf("%dm %ds", minutes, seconds)
	}
	return fmt.Sprintf("%ds", seconds)
}

func formatBytes(n uint64) string {
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case n >= gb:
		return fmt.Sprintf("%.2f GiB", float64(n)/gb)
	case n >= mb:
		return fmt.Sprintf("%.2f MiB", float64(n)/mb)
	case n >= kb:
		return fmt.Sprintf("%.2f KiB", float64(n)/kb)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

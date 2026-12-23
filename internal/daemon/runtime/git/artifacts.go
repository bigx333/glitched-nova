package git

import (
	"context"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"glitched-nova/internal/protocol"
)

const (
	artifactsStart = "<!-- nova-artifacts:start -->"
	artifactsEnd   = "<!-- nova-artifacts:end -->"
)

// PublicArtifactURL only accepts explicit web links. Never infer an external
// address from a daemon bootstrap URL, or include daemon credentials in a PR.
func PublicArtifactURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || strings.ContainsAny(raw, "<>\\ \r\n\t") {
		return false
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return false
	}
	for key := range query {
		if strings.EqualFold(key, "token") || strings.EqualFold(key, "x-nova-token") {
			return false
		}
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if addr, err := netip.ParseAddr(host); err == nil {
		addr = addr.Unmap()
		return addr.IsGlobalUnicast() && !addr.IsPrivate() && addr.Zone() == "" && !netip.MustParsePrefix("100.64.0.0/10").Contains(addr)
	}
	// Require a named domain, rejecting single labels and alternative numeric
	// address forms (127.1, octal, hex) interpreted by browsers as IPv4.
	last := strings.LastIndexByte(host, '.')
	if last < 1 || last == len(host)-1 || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return false
	}
	tld := host[last+1:]
	return tld[0] >= 'a' && tld[0] <= 'z'
}

// FormatPRArtifactsSection replaces only Nova's delimited section. The
// authenticated APIURL and local paths are never candidates for embedding.
func FormatPRArtifactsSection(body string, artifacts []protocol.ThreadArtifact) string {
	var images, links []string
	escape := strings.NewReplacer("\\", "\\\\", "[", "\\[", "]", "\\]", "<", "&lt;", ">", "&gt;", "`", "\\`", "\r", " ", "\n", " ")
	for _, a := range artifacts {
		if !PublicArtifactURL(a.PublicURL) {
			continue
		}
		link := fmt.Sprintf("[%s](<%s>)", escape.Replace(a.FileName), a.PublicURL)
		if a.Kind == protocol.ArtifactScreenshot {
			if len(images) < protocol.MaxPRScreenshots {
				images = append(images, "!"+link)
			}
		} else {
			links = append(links, "- "+link)
		}
	}
	var sections []string
	if len(images) > 0 {
		sections = append(sections, "## Screenshots\n\n"+strings.Join(images, "\n\n"))
	}
	if len(links) > 0 {
		sections = append(sections, "## Artifacts\n\n"+strings.Join(links, "\n"))
	}
	block := ""
	if len(sections) > 0 {
		block = artifactsStart + "\n" + strings.Join(sections, "\n\n") + "\n" + artifactsEnd
	}
	if before, rest, found := strings.Cut(body, artifactsStart); found {
		if _, after, ok := strings.Cut(rest, artifactsEnd); ok {
			return before + block + after
		}
	}
	if block == "" {
		return body
	}
	if strings.TrimSpace(body) == "" {
		return block
	}
	return strings.TrimRight(body, "\r\n") + "\n\n" + block
}

func (c *PullsClient) UpdateArtifacts(ctx context.Context, repoPath string, pr protocol.PullRequest, artifacts []protocol.ThreadArtifact) error {
	body := FormatPRArtifactsSection(pr.Body, artifacts)
	if body == pr.Body {
		return nil
	}
	_, err := c.runGH(ctx, repoPath, "pr", "edit", strconv.Itoa(pr.Number), "--body", body)
	return err
}

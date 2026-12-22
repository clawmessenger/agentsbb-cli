package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/xuangene/xuangene/server/internal/cli"
)

const kfWorkspaceCreateMaxRetries = 3

type kfWorkspaceRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Slug string `json:"slug"`
}

func kfDefaultWorkspaceName(displayName string) string {
	name := strings.TrimSpace(displayName)
	if name == "" {
		return "我的空间"
	}
	return name + " 的空间"
}

func kfDefaultWorkspaceSlug(userID string) string {
	raw := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(userID), "-", ""))
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	hexPart := b.String()
	if len(hexPart) > 8 {
		hexPart = hexPart[:8]
	}
	if hexPart == "" {
		return "u-user"
	}
	return "u-" + hexPart
}

func kfRandomHexSuffix(n int) string {
	b := make([]byte, (n+1)/2)
	if _, err := rand.Read(b); err != nil {
		return strings.Repeat("0", n)
	}
	s := hex.EncodeToString(b)
	if len(s) > n {
		s = s[:n]
	}
	return s
}

func kfDefaultWorkspaceErrorMessage(err error) string {
	var httpErr *cli.HTTPError
	if errors.As(err, &httpErr) {
		switch httpErr.StatusCode {
		case http.StatusForbidden:
			return "workspace creation is disabled on this server"
		case http.StatusConflict:
			return "workspace slug conflict"
		case http.StatusUnauthorized:
			return "authentication was rejected"
		default:
			return fmt.Sprintf("workspace creation failed (HTTP %d)", httpErr.StatusCode)
		}
	}
	if kfIsNetworkError(err) {
		return "could not reach the server"
	}
	return "workspace creation failed"
}

func kfCreateDefaultWorkspace(ctx context.Context, client *cli.APIClient) (kfWorkspaceRef, bool, error) {
	var me struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := client.GetJSON(ctx, "/api/me", &me); err != nil {
		return kfWorkspaceRef{}, false, err
	}
	name := kfDefaultWorkspaceName(me.Name)
	baseSlug := kfDefaultWorkspaceSlug(me.ID)

	var lastErr error
	for attempt := 0; attempt <= kfWorkspaceCreateMaxRetries; attempt++ {
		slug := baseSlug
		if attempt > 0 {
			slug = baseSlug + "-" + kfRandomHexSuffix(4)
		}
		var created kfWorkspaceRef
		err := client.PostJSON(ctx, "/api/workspaces", map[string]string{
			"name": name,
			"slug": slug,
		}, &created)
		if err == nil {
			if strings.TrimSpace(created.ID) == "" {
				return kfWorkspaceRef{}, false, fmt.Errorf("workspace creation returned no id")
			}
			if created.Name == "" {
				created.Name = name
			}
			return created, false, nil
		}
		var httpErr *cli.HTTPError
		if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusConflict {
			return kfWorkspaceRef{}, false, err
		}
		lastErr = err
		var existing []kfWorkspaceRef
		if listErr := client.GetJSON(ctx, "/api/workspaces", &existing); listErr == nil && len(existing) > 0 {
			return existing[0], true, nil
		}
	}
	return kfWorkspaceRef{}, false, lastErr
}

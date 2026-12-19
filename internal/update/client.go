package update

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"time"
)

type Client struct {
	directory string
	client    *http.Client
	checker   *Checker
	version   string
}

func NewClient(directory, version string) *Client {
	return &Client{directory: directory, version: version, checker: NewChecker(), client: &http.Client{
		Timeout: 12 * time.Second,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socketPath(directory))
		}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (c *Client) Status(ctx context.Context) (Status, error) {
	data, err := get(ctx, c.client, "http://updater/status", 4096)
	if err == nil {
		var status Status
		if err := json.Unmarshal(data, &status); err != nil {
			return Status{}, err
		}
		return status, nil
	}
	var pending Status
	if readErr := readUpdateState(c.directory, progressName, &pending); readErr == nil && pending.Managed && pending.Phase == "checking" && pending.Current == c.version {
		return pending, nil
	}
	// Unmanaged installations still see release notifications and setup guidance.
	message := "The integrated updater is unavailable or its release check failed. Check the Piped service logs and update configuration."
	if errors.Is(err, os.ErrPermission) {
		message = "Piped cannot access its integrated updater socket. Check the ownership and permissions of the data directory and updater socket."
	} else if errors.Is(err, os.ErrNotExist) {
		message = "The integrated updater socket is missing. Restart the native Piped service, or start the Docker updater companion for a container installation."
	}
	release, err := c.checker.Latest(ctx, c.version)
	return Status{Current: c.version, Available: release, Phase: "idle", Message: message}, err
}

func (c *Client) Start(ctx context.Context, version string) error {
	// A map containing only strings always has a valid JSON representation.
	data, _ := json.Marshal(map[string]string{"version": version})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://updater/start", bytes.NewReader(data))
	if err != nil {
		return err
	}
	response, err := c.client.Do(req)
	if err != nil {
		return errors.New("integrated updater is unavailable")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		return errors.New("update unavailable or already running; refresh and try again")
	}
	return nil
}

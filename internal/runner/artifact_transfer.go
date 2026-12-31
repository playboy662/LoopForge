package runner

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"agentflow/internal/domain"
)

func (c *Client) uploadTaskOutput(ctx context.Context, taskID, path string, body io.Reader, size int64) (domain.ArtifactBlob, error) {
	var blob domain.ArtifactBlob
	response, err := c.taskArtifactRequest(ctx, http.MethodPut, taskID, "output-file", path, body, size)
	if err != nil {
		return blob, err
	}
	defer response.Body.Close()
	err = json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&blob)
	return blob, err
}

func (c *Client) openTaskInput(ctx context.Context, taskID, path string) (io.ReadCloser, error) {
	response, err := c.taskArtifactRequest(ctx, http.MethodGet, taskID, "input-file", path, nil, 0)
	if err != nil {
		return nil, err
	}
	return response.Body, nil
}

func (c *Client) taskArtifactRequest(ctx context.Context, method, taskID, action, path string, body io.Reader, size int64) (*http.Response, error) {
	requestPath := "/runners/tasks/" + url.PathEscape(taskID) + "/" + action + "?path=" + url.QueryEscape(path)
	return c.artifactRequest(ctx, method, requestPath, body, size)
}

func (c *Client) openPreparationInput(ctx context.Context, runID, nodeID, path string) (io.ReadCloser, error) {
	requestPath := "/runners/runs/" + url.PathEscape(runID) + "/preparation-input?node=" + url.QueryEscape(nodeID) + "&path=" + url.QueryEscape(path)
	response, err := c.artifactRequest(ctx, http.MethodGet, requestPath, nil, 0)
	if err != nil {
		return nil, err
	}
	return response.Body, nil
}

func (c *Client) artifactRequest(ctx context.Context, method, requestPath string, body io.Reader, size int64) (*http.Response, error) {
	if method == http.MethodPut && size == 0 {
		body = http.NoBody
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+requestPath, body)
	if err != nil {
		return nil, err
	}
	if method == http.MethodPut {
		req.ContentLength = size
		req.Header.Set("Content-Type", "application/octet-stream")
		if size != 0 {
			req.Header.Set("Expect", "100-continue")
		}
	}
	if session := c.sessionToken(); session != "" {
		req.Header.Set("Authorization", "Bearer "+session)
	}
	client := *c.http
	client.Timeout = 5 * time.Minute
	response, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if response.StatusCode == http.StatusOK {
		return response, nil
	}
	defer response.Body.Close()
	payload, _ := io.ReadAll(io.LimitReader(response.Body, 2048))
	return nil, runnerResponseError(method, requestPath, response.StatusCode, payload, response.Header)
}

// Retrying the transfer leaves the already executed workload untouched.
func retryTaskTransfer(ctx context.Context, transfer func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return retryFailedTransfer(ctx, transfer(), transfer)
}

// Accept the first error separately so the caller can bound only retries.
func retryFailedTransfer(ctx context.Context, err error, transfer func() error) error {
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil || attempt == 2 || ctx.Err() != nil || errors.Is(err, ErrUnauthorized) || errors.Is(err, ErrTaskLeaseLost) {
			return err
		}
		var response *runnerHTTPError
		if errors.As(err, &response) && !response.retryWithoutDiagnostics && response.status < 500 && response.status != http.StatusTooManyRequests && response.status != http.StatusRequestTimeout {
			return err
		}
		delay := time.Duration(attempt+1) * 200 * time.Millisecond
		if response != nil && response.retryAfter != "" {
			value := strings.TrimSpace(response.retryAfter)
			if seconds, parseErr := strconv.ParseUint(value, 10, 32); parseErr == nil {
				delay = max(delay, time.Duration(seconds)*time.Second)
			} else if date, parseErr := http.ParseTime(value); parseErr == nil {
				delay = max(delay, time.Until(date))
			} else {
				return err
			}
			if deadline, ok := ctx.Deadline(); delay > 30*time.Second || ok && delay >= time.Until(deadline) {
				return err
			}
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		err = transfer()
	}
}

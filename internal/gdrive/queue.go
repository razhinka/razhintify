package gdrive

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"razhintify/internal/domain"
)

// PullAndAckPlayEvents lists all events_*.jsonl files in queue folder,
// downloads and parses each line into domain.PlayEvent (skipping malformed lines),
// and deletes processed files from Drive.
func (c *Client) PullAndAckPlayEvents(ctx context.Context) ([]domain.PlayEvent, error) {
	queueID, err := c.getFolderID(ctx, "queue")
	if err != nil {
		return nil, err
	}

	query := fmt.Sprintf("'%s' in parents and trashed = false", queueID)
	files, err := c.api.ListFiles(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to list queue files: %w", err)
	}

	var allEvents []domain.PlayEvent

	for _, file := range files {
		if !strings.HasPrefix(file.Name, "events_") || !strings.HasSuffix(file.Name, ".jsonl") {
			continue
		}

		rc, err := c.api.DownloadFile(ctx, file.ID)
		if err != nil {
			return nil, fmt.Errorf("failed to download queue file %s: %w", file.Name, err)
		}

		scanner := bufio.NewScanner(rc)
		var fileEvents []domain.PlayEvent
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}

			var ev domain.PlayEvent
			if err := json.Unmarshal([]byte(line), &ev); err != nil {
				// Skip malformed line without failing the batch
				continue
			}
			if ev.EventID == "" {
				continue
			}
			if ev.Weight == 0 && ev.EventType != "" {
				ev.Weight = ev.EventType.DefaultWeight()
			}
			fileEvents = append(fileEvents, ev)
		}
		scanErr := scanner.Err()
		_ = rc.Close()

		if scanErr != nil {
			return nil, fmt.Errorf("error reading queue file %s: %w", file.Name, scanErr)
		}

		// Acknowledge by deleting processed file from Drive
		if err := c.api.DeleteFile(ctx, file.ID); err != nil {
			return nil, fmt.Errorf("failed to delete processed queue file %s: %w", file.Name, err)
		}

		allEvents = append(allEvents, fileEvents...)
	}

	return allEvents, nil
}

// PullAndAckWantedRequests lists all wanted_*.jsonl files in queue folder,
// downloads and parses each line into domain.WantedRequest (skipping malformed lines),
// and deletes processed files from Drive.
func (c *Client) PullAndAckWantedRequests(ctx context.Context) ([]domain.WantedRequest, error) {
	queueID, err := c.getFolderID(ctx, "queue")
	if err != nil {
		return nil, err
	}

	query := fmt.Sprintf("'%s' in parents and trashed = false", queueID)
	files, err := c.api.ListFiles(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to list queue files: %w", err)
	}

	var allRequests []domain.WantedRequest

	for _, file := range files {
		if !strings.HasPrefix(file.Name, "wanted_") || !strings.HasSuffix(file.Name, ".jsonl") {
			continue
		}

		rc, err := c.api.DownloadFile(ctx, file.ID)
		if err != nil {
			return nil, fmt.Errorf("failed to download queue file %s: %w", file.Name, err)
		}

		scanner := bufio.NewScanner(rc)
		var fileRequests []domain.WantedRequest
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}

			var req domain.WantedRequest
			if err := json.Unmarshal([]byte(line), &req); err != nil {
				// Skip malformed line without failing the batch
				continue
			}
			if req.RequestID == "" {
				continue
			}
			fileRequests = append(fileRequests, req)
		}
		scanErr := scanner.Err()
		_ = rc.Close()

		if scanErr != nil {
			return nil, fmt.Errorf("error reading queue file %s: %w", file.Name, scanErr)
		}

		// Acknowledge by deleting processed file from Drive
		if err := c.api.DeleteFile(ctx, file.ID); err != nil {
			return nil, fmt.Errorf("failed to delete processed queue file %s: %w", file.Name, err)
		}

		allRequests = append(allRequests, fileRequests...)
	}

	return allRequests, nil
}

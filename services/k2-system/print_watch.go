package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/control"
)

func (p *platform) localPrintWatchMethod(name string) method {
	return func(ctx context.Context, params json.RawMessage) (any, *control.APIError) {
		var result json.RawMessage
		err := control.CallWithParams(ctx, p.printWatchSocket, name, params, &result)
		return apiResult(result, err)
	}
}

func (p *platform) printWatchGet(ctx context.Context, args map[string]any) (any, error) {
	return p.printWatchRequest(ctx, p.printWatchFeatureMethod, args)
}

func (p *platform) printWatchSet(ctx context.Context, args map[string]any) (any, error) {
	return p.printWatchRequest(ctx, p.printWatchEnabledMethod, args)
}

func (p *platform) printWatchRequest(ctx context.Context, method string, args map[string]any) (any, error) {
	if method == "" || p.printWatchAgent == "" {
		return nil, errors.New("Print Watch agent is not configured")
	}
	body, err := json.Marshal(map[string]any{
		"agent": p.printWatchAgent, "method": method, "arguments": args,
	})
	if err != nil {
		return nil, err
	}
	requestCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost,
		strings.TrimRight(p.moonraker, "/")+"/server/extensions/request", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("Print Watch request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Print Watch request returned %d", resp.StatusCode)
	}
	var response struct {
		Result json.RawMessage `json:"result"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&response); err != nil {
		return nil, err
	}
	if len(response.Result) == 0 || string(response.Result) == "null" {
		return nil, errors.New("Print Watch response has no result")
	}
	return response.Result, nil
}

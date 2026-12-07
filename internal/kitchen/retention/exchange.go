package retention

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/workspace"
)

// CleanupRequest begins a protected client cleanup exchange after local inspection.
type CleanupRequest struct {
	Order      state.OrderID         `json:"order"`
	Inspection *workspace.Inspection `json:"inspection,omitempty"`
	Result     *CleanupResult        `json:"result,omitempty"`
}

// CleanupFrame grants one removal under the server acceptance interlock or returns status.
type CleanupFrame struct {
	Remove           bool    `json:"remove,omitempty"`
	AllowUnpublished bool    `json:"allow_unpublished,omitempty"`
	Status           *Status `json:"status,omitempty"`
	Error            string  `json:"error,omitempty"`
}

// CleanupResult reports completion within the same interlocked exchange.
type CleanupResult struct {
	Removed bool   `json:"removed"`
	Error   string `json:"error,omitempty"`
}

// RemoteCleanup runs local cleanup through a full-duplex authenticated HTTP exchange.
// The caller supplies its connected client and session URL. No successful grant
// survives a broken exchange as permission to start another cleanup attempt.
func RemoteCleanup(ctx context.Context, client *http.Client, url string, id state.OrderID, cleaner Cleaner) (Status, error) {
	var status Status
	if client == nil || cleaner == nil || id == "" {
		return status, ErrValidation
	}
	called := false
	exchange := func(inspection workspace.Inspection, remove func(bool) error) error {
		called = true
		reader, writer := io.Pipe()
		stopCancellation := context.AfterFunc(ctx, func() {
			reader.CloseWithError(ctx.Err())
			writer.CloseWithError(ctx.Err())
		})
		defer stopCancellation()
		defer reader.Close()
		defer writer.Close()
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, reader)
		if err != nil {
			return err
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Expect", "100-continue")
		initial := make(chan error, 1)
		go func() { initial <- json.NewEncoder(writer).Encode(CleanupRequest{Order: id, Inspection: &inspection}) }()
		response, err := client.Do(request)
		if err != nil {
			reader.CloseWithError(err)
			<-initial
			return err
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			reader.CloseWithError(errors.New("cleanup refused"))
			<-initial
			return fmt.Errorf("cleanup exchange refused with HTTP %d", response.StatusCode)
		}
		if err := <-initial; err != nil {
			return err
		}
		decoder := json.NewDecoder(io.LimitReader(response.Body, 4<<20))
		var frame CleanupFrame
		if err := decoder.Decode(&frame); err != nil {
			return err
		}
		if frame.Remove {
			removeErr := remove(frame.AllowUnpublished)
			result := CleanupResult{Removed: removeErr == nil}
			if removeErr != nil {
				result.Error = removeErr.Error()
			}
			if err := json.NewEncoder(writer).Encode(CleanupRequest{Result: &result}); err != nil {
				return errors.Join(removeErr, err)
			}
			if err := decoder.Decode(&frame); err != nil {
				return errors.Join(removeErr, err)
			}
		}
		if frame.Status != nil {
			status = *frame.Status
		}
		if frame.Error != "" {
			return errors.New(frame.Error)
		}
		return nil
	}
	err := cleaner.Cleanup(ctx, id, exchange)
	if !called && err != nil {
		inspectErr := err
		err = exchange(workspace.Inspection{Reason: inspectErr.Error()}, func(bool) error { return inspectErr })
	}
	return status, err
}

package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/projectstore"
)

type kitchenSubmission struct {
	Kitchen       state.KitchenID  `json:"kitchen"`
	Request       state.Request    `json:"request"`
	Creation      config.ProjectID `json:"creation,omitempty"`
	NewProject    *api.NewProject  `json:"new_project,omitempty"`
	CreationOwner string           `json:"creation_owner,omitempty"`
}

// KitchenOrder accepts direct text or a pinned design preview. A retry reads its
// durable submission before consulting design sessions or current registry state.
func (s *Controller) KitchenOrder(ctx context.Context, store *state.Store, direct api.KitchenOrderRequest, design string, revision int) (api.KitchenOrderResponse, *APIError) {
	if strings.TrimSpace(string(direct.Operation)) == "" {
		return api.KitchenOrderResponse{}, &APIError{Code: Validation, Message: "operation is required for safe retries"}
	}
	input, err := json.Marshal(struct {
		Direct   api.KitchenOrderRequest
		Design   string
		Revision int
	}{direct, design, revision})
	if err != nil {
		return api.KitchenOrderResponse{}, kitchenError(err)
	}
	mu := s.HandInMu
	mu.Lock()
	defer mu.Unlock()
	pinned, err := store.Submission(ctx, direct.Operation, input)
	var submission kitchenSubmission
	if err == nil {
		if err = json.Unmarshal(pinned, &submission); err != nil {
			return api.KitchenOrderResponse{}, kitchenError(err)
		}
		if order, err := store.OrderByOperation(ctx, direct.Operation); err == nil {
			return api.KitchenOrderResponse{Order: order}, nil
		} else if !errors.Is(err, state.ErrNotFound) {
			return api.KitchenOrderResponse{}, kitchenError(err)
		}
	} else if !errors.Is(err, state.ErrNotFound) {
		return api.KitchenOrderResponse{}, kitchenError(err)
	} else {
		if _, err := store.Kitchen(ctx, direct.Kitchen); err != nil {
			return api.KitchenOrderResponse{}, kitchenError(err)
		}
		submission = kitchenSubmission{Kitchen: direct.Kitchen}
		if design != "" {
			project, stream, repo, refusal := s.DesignTrace(design)
			if refusal != nil {
				return api.KitchenOrderResponse{}, refusal
			}
			lock := DesignLock(repo, stream)
			if !lock.TryLock() {
				return api.KitchenOrderResponse{}, &APIError{Code: Conflict, Message: "the design session is busy"}
			}
			defer lock.Unlock()
			th, err := repo.DesignerThread(stream)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return api.KitchenOrderResponse{}, kitchenError(err)
			}
			earlier, err := earlierDesignThread(repo, stream)
			if err != nil {
				return api.KitchenOrderResponse{}, kitchenError(err)
			}
			if UnfinishedSessionTurn(th) || UnfinishedSessionTurn(earlier) {
				return api.KitchenOrderResponse{}, &APIError{Code: Conflict, Message: "the design session is busy"}
			}
			brief, latest, err := LatestDesignBrief(repo, stream)
			if err != nil {
				return api.KitchenOrderResponse{}, kitchenError(err)
			}
			if revision < 1 || revision != latest {
				return api.KitchenOrderResponse{}, &APIError{Code: Conflict, Message: "the brief has changed; read the latest brief before submitting"}
			}
			direct.Text, direct.Projects, direct.NewProject = brief.Content, brief.Projects, brief.NewProject
			submission.Request.Design = &state.DesignPin{Project: project, Session: string(stream), BriefRevision: latest}
		}
		if strings.TrimSpace(direct.Text) == "" {
			return api.KitchenOrderResponse{}, &APIError{Code: Validation, Message: "text must not be empty"}
		}
		submission.Request.Text = direct.Text
		if len(direct.Projects) > 0 || direct.NewProject == nil {
			if refusal := s.ValidateProjects(ctx, direct.Projects); refusal != nil {
				return api.KitchenOrderResponse{}, refusal
			}
		}
		for _, project := range direct.Projects {
			selected, err := s.kitchenProject(project)
			if err != nil {
				return api.KitchenOrderResponse{}, kitchenError(err)
			}
			submission.Request.Projects = append(submission.Request.Projects, selected)
		}
		if direct.NewProject != nil {
			normalized, err := NormalizeNewProject(*direct.NewProject)
			if err != nil {
				return api.KitchenOrderResponse{}, &APIError{Code: Validation, Message: err.Error()}
			}
			if refusal := s.CheckDesignNewProject(ctx, &normalized); refusal != nil {
				return api.KitchenOrderResponse{}, refusal
			}
			creation, err := s.ProjectCreation.Reserve()
			if err != nil {
				return api.KitchenOrderResponse{}, kitchenError(err)
			}
			submission.Creation, submission.NewProject = creation, &normalized
			submission.CreationOwner = s.Current().ProjectCreation.RepoOwner
			submission.Request.Projects = append(submission.Request.Projects, state.ProjectSelection{Project: creation, Repository: submission.CreationOwner + "/" + normalized.Repo, SettingsRevision: 1})
			submission.Request.Text += "\n\nEstablish runnable code and checks in the new repository " + submission.CreationOwner + "/" + normalized.Repo + ". Create and maintain useful pull requests through CI and review; leave merging to the owner."
		}
		snapshot, err := json.Marshal(submission)
		if err != nil {
			return api.KitchenOrderResponse{}, kitchenError(err)
		}
		if err := store.PinSubmission(ctx, direct.Operation, input, snapshot); err != nil {
			return api.KitchenOrderResponse{}, kitchenError(err)
		}
		if err := s.Step("kitchen-submission-pinned"); err != nil {
			return api.KitchenOrderResponse{}, kitchenError(err)
		}
	}
	if submission.NewProject != nil {
		current, refusal := s.ProjectCreation.State(submission.Creation)
		if refusal != nil {
			return api.KitchenOrderResponse{}, kitchenPinnedRefusal(refusal)
		}
		if current.State != api.CreationComplete {
			if current.State == api.CreationNotStarted && s.Current().ProjectCreation.RepoOwner != submission.CreationOwner {
				return api.KitchenOrderResponse{}, &APIError{Code: Conflict, Message: "the repository creation owner has changed; restore it before retrying this submission"}
			}
			request := newProjectRequest(submission.Creation, submission.NewProject)
			if current.State == api.CreationPending {
				request = api.ProjectCreateRequest{ID: submission.Creation}
			}
			if _, refusal := s.ProjectCreation.Create(ctx, request); refusal != nil {
				return api.KitchenOrderResponse{}, kitchenPinnedRefusal(refusal)
			}
		}
	}
	order, err := store.CreateOrder(ctx, direct.Operation, submission.Kitchen, submission.Request)
	if err != nil {
		return api.KitchenOrderResponse{}, kitchenError(err)
	}
	if err := s.Step("kitchen-order-accepted"); err != nil {
		return api.KitchenOrderResponse{}, kitchenError(err)
	}
	return api.KitchenOrderResponse{Order: order}, nil
}

func (s *Controller) kitchenProject(project config.ProjectID) (state.ProjectSelection, error) {
	cfg := s.Current()
	settings, revision, err := projectstore.Open(cfg.Root).Load(cfg, "", project)
	if err != nil {
		return state.ProjectSelection{}, err
	}
	return state.ProjectSelection{Project: project, Repository: settings.Project.Upstream, SettingsRevision: revision.Number}, nil
}

func kitchenError(err error) *APIError {
	code := Internal
	if errors.Is(err, state.ErrConflict) {
		code = Conflict
	}
	if errors.Is(err, state.ErrNotFound) {
		code = NotFound
	}
	return &APIError{Code: code, Message: fmt.Sprint(err)}
}

func kitchenPinnedRefusal(refusal *APIError) *APIError {
	if refusal.Code != Validation {
		return refusal
	}
	pinned := *refusal
	pinned.Code = Conflict
	return &pinned
}

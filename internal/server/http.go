package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/fleet"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/web"
)

// Prefix is the path every API route starts with.
const Prefix = "/v1"

// writeBound is how long a write may take to be accepted or refused.
const writeBound = 10 * time.Second

// Route is one API endpoint.
type Route struct {
	Method  string
	Path    string
	Summary string
	handle  func(*Server, http.ResponseWriter, *http.Request) error
}

// Routes lists every endpoint the service serves.
var Routes = []Route{
	{http.MethodGet, "/health", "Report that the API answers, with the age of the board", (*Server).health},
	{http.MethodGet, "/board", "Read current state: every subject, open decision, active turn and active operation", (*Server).getBoard},
	{http.MethodGet, "/inbox", "List the open decisions that wait on the owner", (*Server).inbox},
	{http.MethodGet, "/events", "Follow board changes as server-sent events", (*Server).follow},
	{http.MethodPost, "/projects", "Register a project", (*Server).addProject},
	{http.MethodPost, "/handin", "Hand in work to one project or an ordered list of projects", (*Server).handIn},
	{http.MethodPost, "/decisions/{id}/answer", "Answer an open decision as the owner", (*Server).answer},
	{http.MethodPost, "/transition", "Move a subject to another state as the owner", (*Server).transition},
	{http.MethodPost, "/workgroups/{id}/message", "Send the workgroup's manager a message", (*Server).message},
	{http.MethodGet, "/workgroups/{id}/conversation", "Read the owner's conversation with a workgroup's manager", (*Server).conversation},
	{http.MethodPost, "/design", "Open a design session in a project", (*Server).openDesign},
	{http.MethodPost, "/design/{id}/message", "Send a design session's designer a message", (*Server).designMessage},
	{http.MethodGet, "/design/{id}/conversation", "Read the owner's conversation with a design session's designer", (*Server).designConversation},
	{http.MethodPost, "/design/{id}/start", "Start the work a design session's brief describes", (*Server).startDesign},
	{http.MethodPost, "/workstreams/{id}/rebase", "Rebase a workstream's feature branch onto upstream", (*Server).rebase},
	{http.MethodPost, "/workstreams/{id}/revise", "Open a revision of a workstream's plan or spec, or of its project's charter", (*Server).revise},
	{http.MethodGet, "/history/{scope}", "Read one page of a workstream's or workgroup's history, of one kind when kind is given", (*Server).history},
	{http.MethodGet, "/documents/{scope}", "List a scope's documents", (*Server).documents},
	{http.MethodGet, "/documents/{scope}/{path...}", "Read a document revision", (*Server).document},
	{http.MethodPut, "/documents/{scope}/{path...}", "Write the next revision of a document as the owner", (*Server).putDocument},
	{http.MethodGet, "/blobs/{scope}/{name}", "Read a stored body, such as a prompt or check output", (*Server).blob},
	{http.MethodGet, "/clients", "List the machines that run sessions, with their slots", (*Server).clients},
	{http.MethodPost, "/clients/connect", "Connect a machine that runs sessions for the service", (*Server).clientConnect},
	{http.MethodPost, "/clients/{id}/claim", "Wait for a turn placed on a client", (*Server).clientClaim},
	{http.MethodGet, "/clients/{id}/turns/{turn}/view", "Download a placed turn's view as an archive", (*Server).clientView},
	{http.MethodPut, "/clients/{id}/turns/{turn}/view", "Return a writable turn's view as an archive", (*Server).clientReturn},
	{http.MethodPost, "/clients/{id}/turns/{turn}/tool", "Run one tool call of a placed turn", (*Server).clientTool},
	{http.MethodPost, "/clients/{id}/turns/{turn}/result", "Report the end of a placed turn's session", (*Server).clientResult},
	{http.MethodPost, "/transcribe", "Transcribe one recorded audio clip, sent as the request body with its content type", (*Server).transcribe},
	{http.MethodPut, "/pause", "Pause the factory", (*Server).pause},
	{http.MethodDelete, "/pause", "Resume the factory", (*Server).resume},
}

// Handler serves the API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if !web.Serve(w, r) {
			http.NotFound(w, r)
		}
	})
	for _, route := range Routes {
		mux.HandleFunc(route.Method+" "+Prefix+route.Path, func(w http.ResponseWriter, r *http.Request) {
			if err := route.handle(s, w, r); err != nil {
				s.fail(w, err)
			}
		})
	}
	return mux
}

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	status, code := http.StatusInternalServerError, "internal"
	var refused *core.Refused
	var bad *badInput
	switch {
	case errors.As(err, &refused):
		status, code = http.StatusConflict, "refused"
	case errors.As(err, &bad):
		status, code = http.StatusBadRequest, "malformed_input"
	case errors.Is(err, store.ErrNotFound):
		status, code = http.StatusNotFound, "not_found"
	case errors.Is(err, store.ErrConflict):
		status, code = http.StatusConflict, "conflict"
	case errors.Is(err, context.DeadlineExceeded):
		status, code = http.StatusServiceUnavailable, "unavailable"
	}
	if status == http.StatusInternalServerError {
		s.log.Error("request failed", "error", err.Error())
	}
	reply(w, status, map[string]apiError{"error": {code, err.Error()}})
}

type badInput struct{ problem string }

func (e *badInput) Error() string { return e.problem }

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func decodeBody(r *http.Request, v any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 4<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil {
		return &badInput{"the request body is not the expected JSON: " + err.Error()}
	}
	return nil
}

func (s *Server) write(r *http.Request, fn func(tx *store.Tx) error) error {
	ctx, cancel := context.WithTimeout(r.Context(), writeBound)
	defer cancel()
	if err := s.Store.Update(ctx, fn); err != nil {
		return err
	}
	s.Scheduler.Wake()
	return s.rebuild(ctx)
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) error {
	b := s.Current()
	reply(w, http.StatusOK, map[string]any{"api": "ok", "as_of": b.AsOf, "age_seconds": s.now().Sub(b.AsOf).Seconds(), "paused": b.Paused, "dictation": s.Config.Transcribe.URL != ""})
	return nil
}

func (s *Server) getBoard(w http.ResponseWriter, _ *http.Request) error {
	reply(w, http.StatusOK, s.Current())
	return nil
}

// Inbox is the open decisions that wait on the owner.
type Inbox struct {
	AsOf      time.Time        `json:"as_of"`
	Decisions []store.Decision `json:"decisions"`
}

func (s *Server) inbox(w http.ResponseWriter, _ *http.Request) error {
	b := s.Current()
	out := Inbox{AsOf: b.AsOf, Decisions: []store.Decision{}}
	for _, d := range b.Decisions {
		if d.Answerer == string(machine.AnswerOwner) {
			out.Decisions = append(out.Decisions, d)
		}
	}
	reply(w, http.StatusOK, out)
	return nil
}

func (s *Server) follow(w http.ResponseWriter, r *http.Request) error {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return errors.New("this connection cannot stream")
	}
	changes, stop := s.events.subscribe()
	defer stop()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	send := func() {
		fmt.Fprintf(w, "event: board\ndata: {\"as_of\":%q}\n\n", s.Current().AsOf.Format(time.RFC3339Nano))
		flusher.Flush()
	}
	send()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case <-changes:
			send()
		}
	}
}

// ProjectRequest registers a project.
type ProjectRequest struct {
	Name string `json:"name"`
	// ID keeps an identifier the project already has elsewhere, such as in
	// Hearsay, where its memory is held under it. Empty assigns a new one.
	ID string `json:"id,omitempty"`
	flow.ProjectData
}

func (s *Server) addProject(w http.ResponseWriter, r *http.Request) error {
	var in ProjectRequest
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	if strings.TrimSpace(in.Name) == "" || in.Upstream == "" || in.Clone == "" || in.BaseBranch == "" {
		return &badInput{"a project needs name, upstream, clone and base_branch"}
	}
	if in.ID != "" && !projectID.MatchString(in.ID) {
		return &badInput{"a project id is p_ followed by 1 to 64 lower-case letters and digits"}
	}
	var project store.Subject
	err := s.write(r, func(tx *store.Tx) error {
		existing, err := tx.Reader().ByKind(string(machine.Project))
		if err != nil {
			return err
		}
		for _, p := range existing {
			if p.Name == in.Name || p.ID == in.ID {
				return &core.Refused{Reason: fmt.Sprintf("project %s is already registered as %s", p.Name, p.ID)}
			}
		}
		id := in.ID
		if id == "" {
			id = core.NewID("p")
		}
		project, err = tx.Create(store.Subject{ID: id, Kind: string(machine.Project), Project: id, Name: in.Name, State: "active"}, in.ProjectData)
		return err
	})
	if err != nil {
		return err
	}
	reply(w, http.StatusCreated, project)
	return nil
}

var projectID = regexp.MustCompile(`^p_[a-z0-9]{1,64}$`)

// HandInResponse names what a hand-in created.
type HandInResponse struct {
	Workgroup   string   `json:"workgroup"`
	Workstreams []string `json:"workstreams"`
}

func (s *Server) handIn(w http.ResponseWriter, r *http.Request) error {
	var in flow.HandIn
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	var out HandInResponse
	err := s.write(r, func(tx *store.Tx) error {
		group, members, err := s.Flow.HandIn(tx, in)
		if err != nil {
			return err
		}
		out.Workgroup = group.ID
		for _, m := range members {
			out.Workstreams = append(out.Workstreams, m.ID)
		}
		return nil
	})
	if err != nil {
		return err
	}
	reply(w, http.StatusAccepted, out)
	return nil
}

// AnswerRequest answers a decision.
type AnswerRequest struct {
	Option string `json:"option"`
	Text   string `json:"text,omitempty"`
}

func (s *Server) answer(w http.ResponseWriter, r *http.Request) error {
	var in AnswerRequest
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	err := s.write(r, func(tx *store.Tx) error {
		return s.Core.Answer(tx, r.PathValue("id"), machine.AnswerOwner, in.Option, in.Text, 0)
	})
	if err != nil {
		return err
	}
	reply(w, http.StatusOK, map[string]string{"decision": r.PathValue("id"), "state": store.DecisionAnswered})
	return nil
}

// TransitionRequest moves a subject.
type TransitionRequest struct {
	Subject string `json:"subject"`
	To      string `json:"to"`
	Note    string `json:"note,omitempty"`
}

func (s *Server) transition(w http.ResponseWriter, r *http.Request) error {
	var in TransitionRequest
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	var moved store.Subject
	err := s.write(r, func(tx *store.Tx) (err error) {
		moved, err = s.Core.Transition(tx, in.Subject, machine.State(in.To), core.OwnerActor, in.Note)
		return err
	})
	if err != nil {
		return err
	}
	reply(w, http.StatusOK, moved)
	return nil
}

func (s *Server) message(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Text string `json:"text"`
	}
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	if err := s.write(r, func(tx *store.Tx) error { return s.Flow.Say(tx, r.PathValue("id"), in.Text) }); err != nil {
		return err
	}
	reply(w, http.StatusAccepted, map[string]string{"workgroup": r.PathValue("id")})
	return nil
}

// Message is one entry of a conversation with a manager.
type Message struct {
	Turn  string    `json:"turn"`
	From  string    `json:"from"`
	Text  string    `json:"text"`
	At    time.Time `json:"at"`
	State string    `json:"state,omitempty"`
}

func (s *Server) conversation(w http.ResponseWriter, r *http.Request) error {
	return s.thread(w, r, flow.ManagerThread(r.PathValue("id")), "manager")
}

func (s *Server) designConversation(w http.ResponseWriter, r *http.Request) error {
	return s.thread(w, r, flow.DesignThread(r.PathValue("id")), "designer")
}

func (s *Server) thread(w http.ResponseWriter, r *http.Request, name, role string) error {
	var thread []store.Turn
	if err := s.Store.View(r.Context(), func(rd *store.Reader) (err error) {
		thread, err = rd.Thread(name)
		return
	}); err != nil {
		return err
	}
	out := []Message{}
	for _, turn := range thread {
		if text, ok := strings.CutPrefix(turn.Note, "The owner wrote to you:\n\n"); ok {
			out = append(out, Message{Turn: turn.ID, From: "owner", Text: text, At: turn.Queued, State: turn.State})
		}
		if turn.Response == "" {
			continue
		}
		body, err := s.Store.Blob(turn.Response)
		if err != nil {
			return err
		}
		out = append(out, Message{Turn: turn.ID, From: role, Text: string(body), At: turn.Ended})
	}
	reply(w, http.StatusOK, map[string]any{"messages": out})
	return nil
}

func (s *Server) rebase(w http.ResponseWriter, r *http.Request) error {
	if err := s.write(r, func(tx *store.Tx) error { return s.Flow.StartRebase(tx, r.PathValue("id"), core.OwnerActor, "") }); err != nil {
		return err
	}
	reply(w, http.StatusAccepted, map[string]string{"workstream": r.PathValue("id")})
	return nil
}

func (s *Server) revise(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Reason  string `json:"reason"`
		Charter bool   `json:"charter,omitempty"`
	}
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	var revision store.Subject
	if err := s.write(r, func(tx *store.Tx) (err error) {
		revision, err = s.Flow.Revise(tx, r.PathValue("id"), in.Reason, in.Charter, core.OwnerActor)
		return
	}); err != nil {
		return err
	}
	reply(w, http.StatusAccepted, revision)
	return nil
}

func (s *Server) openDesign(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Project string `json:"project"`
	}
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	var session store.Subject
	if err := s.write(r, func(tx *store.Tx) (err error) { session, err = s.Flow.OpenDesign(tx, in.Project); return }); err != nil {
		return err
	}
	reply(w, http.StatusCreated, session)
	return nil
}

func (s *Server) designMessage(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Text string `json:"text"`
	}
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	if err := s.write(r, func(tx *store.Tx) error { return s.Flow.Design(tx, r.PathValue("id"), in.Text) }); err != nil {
		return err
	}
	reply(w, http.StatusAccepted, map[string]string{"design": r.PathValue("id")})
	return nil
}

func (s *Server) startDesign(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Revision int `json:"revision"`
	}
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	if err := s.write(r, func(tx *store.Tx) error { return s.Flow.StartDesign(tx, r.PathValue("id"), in.Revision) }); err != nil {
		return err
	}
	reply(w, http.StatusAccepted, map[string]string{"design": r.PathValue("id")})
	return nil
}

func (s *Server) history(w http.ResponseWriter, r *http.Request) error {
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	var page []store.Event
	if err := s.Store.View(r.Context(), func(rd *store.Reader) (err error) {
		page, err = rd.HistoryOf(r.PathValue("scope"), r.URL.Query().Get("kind"), after, limit)
		return
	}); err != nil {
		return err
	}
	if page == nil {
		page = []store.Event{}
	}
	reply(w, http.StatusOK, map[string]any{"events": page})
	return nil
}

func (s *Server) documents(w http.ResponseWriter, r *http.Request) error {
	var index []store.Document
	if err := s.Store.View(r.Context(), func(rd *store.Reader) (err error) {
		index, err = rd.DocumentIndex(r.PathValue("scope"))
		return
	}); err != nil {
		return err
	}
	if index == nil {
		index = []store.Document{}
	}
	reply(w, http.StatusOK, map[string]any{"documents": index})
	return nil
}

func (s *Server) document(w http.ResponseWriter, r *http.Request) error {
	revision, _ := strconv.Atoi(r.URL.Query().Get("revision"))
	var d store.Document
	if err := s.Store.View(r.Context(), func(rd *store.Reader) (err error) {
		d, err = rd.Document(r.PathValue("scope"), r.PathValue("path"), revision)
		return
	}); err != nil {
		return err
	}
	reply(w, http.StatusOK, d)
	return nil
}

// DocumentRequest writes a document revision. Revision is the revision the
// writer read, 0 for a document that does not exist yet.
type DocumentRequest struct {
	Content  string `json:"content"`
	Revision int    `json:"revision"`
}

func (s *Server) putDocument(w http.ResponseWriter, r *http.Request) error {
	var in DocumentRequest
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	var d store.Document
	err := s.write(r, func(tx *store.Tx) (err error) {
		if _, err = tx.Reader().Subject(r.PathValue("scope")); err != nil {
			return err
		}
		d, err = tx.PutDocument(r.PathValue("scope"), r.PathValue("path"), in.Content, "owner", in.Revision)
		return err
	})
	if err != nil {
		return err
	}
	d.Content = ""
	reply(w, http.StatusOK, d)
	return nil
}

func (s *Server) blob(w http.ResponseWriter, r *http.Request) error {
	data, err := s.Store.Blob(r.PathValue("scope") + "/" + r.PathValue("name"))
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write(data)
	return nil
}

func (s *Server) pause(w http.ResponseWriter, r *http.Request) error {
	if err := s.SetPaused(r.Context(), true); err != nil {
		return err
	}
	reply(w, http.StatusOK, map[string]bool{"paused": true})
	return nil
}

func (s *Server) resume(w http.ResponseWriter, r *http.Request) error {
	if err := s.SetPaused(r.Context(), false); err != nil {
		return err
	}
	reply(w, http.StatusOK, map[string]bool{"paused": false})
	return nil
}

func (s *Server) clients(w http.ResponseWriter, _ *http.Request) error {
	reply(w, http.StatusOK, map[string]any{"clients": s.Fleet.Clients()})
	return nil
}

func (s *Server) clientConnect(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Name  string `json:"name"`
		Slots int    `json:"slots"`
	}
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	id, err := s.Fleet.Connect(in.Name, in.Slots)
	if err != nil {
		return err
	}
	reply(w, http.StatusOK, map[string]string{"client": id})
	return nil
}

func (s *Server) clientClaim(w http.ResponseWriter, r *http.Request) error {
	wait, err := time.ParseDuration(r.URL.Query().Get("wait"))
	if err != nil || wait <= 0 || wait > time.Minute {
		wait = 25 * time.Second
	}
	offer, err := s.Fleet.Claim(r.Context(), r.PathValue("id"), wait)
	if err != nil {
		return err
	}
	if offer == nil {
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	reply(w, http.StatusOK, offer)
	return nil
}

func (s *Server) clientView(w http.ResponseWriter, r *http.Request) error {
	return s.Fleet.View(r.PathValue("id"), r.PathValue("turn"), w)
}

func (s *Server) clientReturn(w http.ResponseWriter, r *http.Request) error {
	if err := s.Fleet.Return(r.PathValue("id"), r.PathValue("turn"), r); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) clientTool(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	}
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	text, err := s.Fleet.Tool(r.Context(), r.PathValue("id"), r.PathValue("turn"), in.Name, in.Input)
	if err != nil {
		return err
	}
	reply(w, http.StatusOK, map[string]string{"text": text})
	return nil
}

func (s *Server) clientResult(w http.ResponseWriter, r *http.Request) error {
	var in fleet.Outcome
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	if err := s.Fleet.Finish(r.PathValue("id"), r.PathValue("turn"), in); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

const maxClip = 25 << 20

func (s *Server) transcribe(w http.ResponseWriter, r *http.Request) error {
	cfg := s.Config.Transcribe
	if cfg.URL == "" {
		return &core.Refused{Reason: "dictation is not configured; set [transcribe] url"}
	}
	clip, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxClip))
	if err != nil || len(clip) == 0 {
		return &badInput{"send one audio clip of at most 25 MiB as the request body"}
	}
	var form bytes.Buffer
	parts := multipart.NewWriter(&form)
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", `form-data; name="file"; filename="clip.webm"`)
	header.Set("Content-Type", firstNonEmpty(r.Header.Get("Content-Type"), "audio/webm"))
	file, err := parts.CreatePart(header)
	if err != nil {
		return err
	}
	file.Write(clip)
	if cfg.Model != "" {
		parts.WriteField("model", cfg.Model)
	}
	parts.WriteField("response_format", "json")
	parts.Close()
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.URL, &form)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", parts.FormDataContentType())
	if key := os.Getenv(cfg.APIKeyEnv); cfg.APIKeyEnv != "" && key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	client := s.http
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return &core.Refused{Reason: "the transcription service did not answer"}
	}
	defer resp.Body.Close()
	var out struct {
		Text string `json:"text"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out) != nil {
		return &core.Refused{Reason: fmt.Sprintf("the transcription service answered HTTP %d", resp.StatusCode)}
	}
	reply(w, http.StatusOK, map[string]string{"text": strings.TrimSpace(out.Text)})
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

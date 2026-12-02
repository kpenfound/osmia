package trace

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/kpenfound/osmia/internal/config"
)

type recordCache struct {
	mu          sync.Mutex
	loaded      bool
	seq         int64
	records     []Record
	byType      map[reflect.Type][]Record
	byPath      map[string][]Record
	paths       []string
	documentSeq map[string]map[int]int64
	byID        map[string][]Record
	bodies      map[string]map[int]int64
	errs        []error
	latest      map[string]Record
	documents   map[string]string
	origins     map[config.WorkstreamID]*conversationImport
}

func (r *Repository) decodeRow(body string) (Record, error) {
	r.decoded.Add(1)
	v, err := decodeRecord([]byte(body))
	if err == nil {
		err = validate(v)
	}
	return v, err
}

func (r *Repository) refresh() error {
	c := &r.cache
	if r.reads == nil {
		return fmt.Errorf("%w: trace repository is closed", ErrLocked)
	}
	ctx := context.Background()
	if err := r.checkManifest(); err != nil {
		return err
	}
	if !c.loaded {
		c.loaded = true
		c.byType, c.byPath, c.byID, c.bodies = map[reflect.Type][]Record{}, map[string][]Record{}, map[string][]Record{}, map[string]map[int]int64{}
		c.documentSeq = map[string]map[int]int64{}
		c.latest, c.documents, c.origins = map[string]Record{}, map[string]string{}, map[config.WorkstreamID]*conversationImport{}
	}
	stmt, err := r.readStatement("SELECT seq, path, body FROM records WHERE seq > ? ORDER BY seq")
	if err != nil {
		return err
	}
	rows, err := stmt.QueryContext(ctx, c.seq)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var seq int64
		var name, body string
		if err := rows.Scan(&seq, &name, &body); err != nil {
			return err
		}
		c.seq = seq
		v, err := r.decodeRow(body)
		if err == nil {
			h := v.header()
			if (h.Project != r.project && !r.importedConversationRecord(ctx, v)) || (h.Workstream != "" && h.Workstream != r.stream) || recordPath(v) != name {
				err = fmt.Errorf("record identity does not match its trace path")
			}
		}
		if err == nil {
			err = revision(c.latest[recordKey(v)], v)
		}
		if err == nil {
			if d, ok := v.(Document); ok {
				p := scopePath(d.Header) + d.Path
				if id, ok := c.documents[p]; ok && id != d.ID {
					err = fmt.Errorf("document path has multiple identities")
				}
				c.documents[p] = d.ID
			}
		}
		if err != nil {
			c.errs = append(c.errs, fmt.Errorf("%s#%d: %w", name, seq, err))
			continue
		}
		switch value := v.(type) {
		case Document:
			if IsToolAudit(value) {
				value.Content = ""
				v = value
				c.rememberBody(v, seq)
			}
		case TurnRequest:
			value.SystemPrompt, value.Context, value.Prompt, value.History = "", "", "", ""
			v = value
			c.rememberBody(v, seq)
		}
		c.latest[recordKey(v)] = v
		c.records = append(c.records, v)
		c.byType[reflect.TypeOf(v)] = append(c.byType[reflect.TypeOf(v)], v)
		c.byID[recordKey(v)] = append(c.byID[recordKey(v)], v)
		if d, ok := v.(Document); ok {
			p := scopePath(d.Header) + d.Path
			if _, found := c.byPath[p]; !found {
				i, _ := slices.BinarySearch(c.paths, p)
				c.paths = slices.Insert(c.paths, i, p)
			}
			c.byPath[p] = append(c.byPath[p], v)
			if c.documentSeq[recordKey(v)] == nil {
				c.documentSeq[recordKey(v)] = map[int]int64{}
			}
			c.documentSeq[recordKey(v)][d.Revision] = seq
		}
	}
	return rows.Err()
}

func (r *Repository) checkManifest() error {
	if r.stream == "" {
		_, err := r.readManifest("project.json", "osmia.trace.project", "")
		return err
	}
	_, err := r.workstreamManifest(r.stream)
	return err
}

func (c *recordCache) rememberBody(v Record, seq int64) {
	id := recordKey(v)
	if c.bodies[id] == nil {
		c.bodies[id] = map[int]int64{}
	}
	c.bodies[id][v.header().Revision] = seq
}

func (r *Repository) materialize(v Record) (Record, error) {
	if seq := r.cache.bodies[recordKey(v)][v.header().Revision]; seq != 0 {
		var body string
		stmt, err := r.readStatement("SELECT body FROM records WHERE seq = ?")
		if err != nil {
			return nil, err
		}
		if err := stmt.QueryRowContext(context.Background(), seq).Scan(&body); err != nil {
			return nil, err
		}
		return r.decodeRow(body)
	}
	return cloneRecord(v), nil
}

// RecordMetadata returns independent records in commit order without tool-audit
// contents or turn-request prompts, context and history. Other fields are intact.
func RecordMetadata(r *Repository, stream config.WorkstreamID) ([]Record, error) {
	target, err := r.questionRead(stream)
	if err != nil {
		return nil, err
	}
	records, err := target.metadata()
	records = slices.DeleteFunc(records, func(v Record) bool { return v.header().Workstream != stream })
	return records, err
}

func (r *Repository) metadata() ([]Record, error) {
	c := &r.cache
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := r.refresh(); err != nil {
		return nil, err
	}
	var out []Record
	for _, record := range c.records {
		out = append(out, cloneRecord(record))
	}
	return out, errors.Join(c.errs...)
}

func (r *Repository) records(keep func(Record) bool) ([]Record, error) {
	return r.indexedRecords(nil, keep)
}

func (r *Repository) indexedRecords(selectRecords func(*recordCache) []Record, keep func(Record) bool) ([]Record, error) {
	c := &r.cache
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := r.refresh(); err != nil {
		return nil, err
	}
	source := c.records
	if selectRecords != nil {
		source = selectRecords(c)
	}
	var records []Record
	for _, v := range source {
		if keep == nil || keep(v) {
			value, err := r.materialize(v)
			if err != nil {
				return nil, err
			}
			records = append(records, value)
		}
	}
	return records, errors.Join(c.errs...)
}

func (r *Repository) cachedDocument(scope config.WorkstreamID, path string) (Document, bool, error) {
	c := &r.cache
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := r.refresh(); err != nil {
		return Document{}, false, err
	}
	if err := errors.Join(c.errs...); err != nil {
		return Document{}, false, err
	}
	id, ok := c.documents[scopePath(Header{Workstream: scope})+path]
	if !ok {
		return Document{}, false, nil
	}
	d, ok := c.latest[recordKey(Document{Header: Header{Workstream: scope, ID: id}})].(Document)
	if !ok {
		return Document{}, false, nil
	}
	value, err := r.materialize(d)
	if err != nil {
		return Document{}, false, err
	}
	return value.(Document), true, nil
}

// Documents returns document revisions matching path prefixes in commit order.
// With no prefixes it returns every document. Audits are included only when
// includeAudits is true. Returned records are independent of the cache.
func Documents(r *Repository, stream config.WorkstreamID, includeAudits bool, prefixes ...string) ([]Document, error) {
	target, err := r.questionRead(stream)
	if err != nil {
		return nil, err
	}
	records, err := target.indexedRecords(func(c *recordCache) []Record {
		if len(prefixes) == 0 {
			return c.byType[reflect.TypeFor[Document]()]
		}
		var records []Record
		seen := map[string]bool{}
		for _, prefix := range prefixes {
			prefix = scopePath(Header{Workstream: stream}) + prefix
			i, _ := slices.BinarySearch(c.paths, prefix)
			for ; i < len(c.paths) && strings.HasPrefix(c.paths[i], prefix); i++ {
				path := c.paths[i]
				if !seen[path] {
					records = append(records, c.byPath[path]...)
					seen[path] = true
				}
			}
		}
		slices.SortFunc(records, func(a, b Record) int {
			x, y := c.documentSeq[recordKey(a)][a.header().Revision], c.documentSeq[recordKey(b)][b.header().Revision]
			if x < y {
				return -1
			}
			if x > y {
				return 1
			}
			return 0
		})
		return records
	}, func(v Record) bool {
		d := v.(Document)
		return d.Workstream == stream && (includeAudits || !IsToolAudit(d)) && (len(prefixes) == 0 || slices.ContainsFunc(prefixes, func(prefix string) bool { return strings.HasPrefix(d.Path, prefix) }))
	})
	var out []Document
	for _, record := range records {
		out = append(out, record.(Document))
	}
	return out, err
}

// DocumentsByID returns the revisions of one document in commit order.
func DocumentsByID(r *Repository, stream config.WorkstreamID, ids ...string) ([]Document, error) {
	target, err := r.questionRead(stream)
	if err != nil {
		return nil, err
	}
	records, err := target.indexedRecords(func(c *recordCache) []Record {
		var records []Record
		for _, id := range ids {
			records = append(records, c.byID[string(stream)+"/"+kind(Document{})+"/"+id]...)
		}
		slices.SortFunc(records, func(a, b Record) int {
			x, y := c.documentSeq[recordKey(a)][a.header().Revision], c.documentSeq[recordKey(b)][b.header().Revision]
			if x < y {
				return -1
			}
			if x > y {
				return 1
			}
			return 0
		})
		return records
	}, nil)
	var out []Document
	for _, record := range records {
		out = append(out, record.(Document))
	}
	return out, err
}

// DocumentRevisions returns a path's revisions in commit order.
func DocumentRevisions(r *Repository, stream config.WorkstreamID, path string) ([]Document, error) {
	target, err := r.questionRead(stream)
	if err != nil {
		return nil, err
	}
	records, err := target.indexedRecords(func(c *recordCache) []Record { return c.byPath[scopePath(Header{Workstream: stream})+path] }, nil)
	var out []Document
	for _, record := range records {
		out = append(out, record.(Document))
	}
	return out, err
}

// LatestDocument returns the latest revision at path, if recorded.
func LatestDocument(r *Repository, stream config.WorkstreamID, path string) (Document, bool, error) {
	target, err := r.questionRead(stream)
	if err != nil {
		return Document{}, false, err
	}
	return target.cachedDocument(stream, path)
}

func (r *Repository) scan() ([]Record, []config.WorkstreamID, error) {
	records, err := r.metadata()
	var streams []config.WorkstreamID
	if r.stream != "" {
		streams = []config.WorkstreamID{r.stream}
	}
	return records, streams, err
}

func (r *Repository) resetCache() {
	r.cache.loaded, r.cache.seq, r.cache.records, r.cache.errs, r.cache.latest, r.cache.documents, r.cache.origins = false, 0, nil, nil, nil, nil, nil
	r.cache.byType, r.cache.byPath, r.cache.byID, r.cache.bodies = nil, nil, nil, nil
	r.cache.paths, r.cache.documentSeq = nil, nil
	r.manifestsMu.Lock()
	r.manifests = nil
	r.manifestsMu.Unlock()
}

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func (r *Repository) latestRevision(ctx context.Context, q querier, v Record) (Record, error) {
	h := v.header()
	var body string
	err := q.QueryRowContext(ctx, "SELECT body FROM records WHERE path = ? AND schema = ? AND id = ? ORDER BY revision DESC LIMIT 1", recordPath(v), h.Schema, h.ID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	previous, err := r.decodeRow(body)
	if err != nil {
		return nil, fmt.Errorf("%s: latest revision of %s: %w", recordPath(v), h.ID, err)
	}
	return previous, nil
}

func documentIdentity(ctx context.Context, q querier, scope config.WorkstreamID, path string) (string, bool, error) {
	var id string
	err := q.QueryRowContext(ctx, "SELECT id FROM records WHERE schema = 'osmia.trace.document' AND path = ? AND CASE WHEN json_valid(body) THEN json_extract(body, '$.path') END = ? ORDER BY seq LIMIT 1", scopePath(Header{Workstream: scope})+"documents.jsonl", path).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return id, err == nil, err
}

func (r *Repository) latestDocument(ctx context.Context, q querier, scope config.WorkstreamID, path string) (Document, error) {
	var body string
	err := q.QueryRowContext(ctx, "SELECT body FROM records WHERE schema = 'osmia.trace.document' AND path = ? AND CASE WHEN json_valid(body) THEN json_extract(body, '$.path') END = ? ORDER BY seq DESC LIMIT 1", scopePath(Header{Workstream: scope})+"documents.jsonl", path).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return Document{}, fmt.Errorf("%s%s: %w", scopePath(Header{Workstream: scope}), path, fs.ErrNotExist)
	}
	if err != nil {
		return Document{}, err
	}
	v, err := r.decodeRow(body)
	if err != nil {
		return Document{}, err
	}
	d, ok := v.(Document)
	if !ok {
		return Document{}, fmt.Errorf("%s: not a document", path)
	}
	return d, nil
}

const (
	latestDocumentSeqQuery  = "SELECT seq FROM records WHERE path = ? AND id = ? AND schema = 'osmia.trace.document' ORDER BY revision DESC LIMIT 1"
	latestDocumentByIDQuery = "SELECT body, revision FROM records WHERE path = ? AND id = ? AND schema = 'osmia.trace.document' ORDER BY revision DESC LIMIT 1"
)

func (r *Repository) latestDocumentByID(scope config.WorkstreamID, id, path string) (Document, error) {
	target, err := r.scoped(scope)
	if err != nil {
		return Document{}, err
	}
	if target.reads == nil {
		return Document{}, fmt.Errorf("%w: trace repository is closed", ErrLocked)
	}
	var body string
	var revision int
	stmt, err := target.readStatement(latestDocumentByIDQuery)
	if err != nil {
		return Document{}, err
	}
	err = stmt.QueryRowContext(context.Background(), scopePath(Header{Workstream: scope})+"documents.jsonl", id).Scan(&body, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		return Document{}, fs.ErrNotExist
	}
	if err != nil {
		return Document{}, err
	}
	v, err := target.decodeRow(body)
	if err != nil {
		return Document{}, err
	}
	d, ok := v.(Document)
	if !ok || d.ID != id || d.Revision != revision || d.Workstream != scope || d.Project != target.Project() || d.Path != path {
		return Document{}, fmt.Errorf("%s: document identity does not match its trace path", path)
	}
	return d, nil
}

// LatestProjectDocument returns the latest revision of the project document id
// at path, and whether one is recorded. It reads the one row the record index
// finds, never the project's documents.
func (r *Repository) LatestProjectDocument(id, path string) (Document, bool, error) {
	d, err := r.latestDocumentByID("", id, path)
	if errors.Is(err, fs.ErrNotExist) {
		return Document{}, false, nil
	}
	return d, err == nil, err
}

func recordedIDs(ctx context.Context, q querier, path string, ids []string) (map[string]bool, error) {
	found := map[string]bool{}
	for _, id := range ids {
		var one int
		err := q.QueryRowContext(ctx, "SELECT 1 FROM records WHERE path = ? AND id = ? LIMIT 1", path, id).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		found[id] = true
	}
	return found, nil
}

func (r *Repository) file(name string) ([]byte, error) {
	db := r.reads
	if db == nil {
		return nil, fmt.Errorf("%w: trace repository is closed", ErrLocked)
	}
	ctx := context.Background()
	var content []byte
	err := db.QueryRowContext(ctx, "SELECT content FROM files WHERE path = ?", name).Scan(&content)
	if err == nil {
		return content, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	scope, path := config.WorkstreamID(""), name
	if rest, ok := cutWorkstreamPrefix(name); ok {
		scope, path = rest.stream, rest.path
	}
	if documentPath(path, scope != "") != nil {
		return nil, fmt.Errorf("%s: %w", name, fs.ErrNotExist)
	}
	d, err := r.latestDocument(ctx, db, scope, path)
	if err != nil {
		return nil, err
	}
	if scope == "" && prose(d.Path) && d.Content == "" {
		return nil, fmt.Errorf("%s: %w", name, fs.ErrNotExist)
	}
	return []byte(d.Content), nil
}

type scopedPath struct {
	stream config.WorkstreamID
	path   string
}

func cutWorkstreamPrefix(name string) (scopedPath, bool) {
	const prefix = "workstreams/"
	if len(name) <= len(prefix) || name[:len(prefix)] != prefix {
		return scopedPath{}, false
	}
	rest := name[len(prefix):]
	for i := 0; i < len(rest); i++ {
		if rest[i] == '/' {
			id, err := config.ParseWorkstreamID(rest[:i])
			if err != nil {
				return scopedPath{}, false
			}
			return scopedPath{id, rest[i+1:]}, true
		}
	}
	return scopedPath{}, false
}

func clonePointer[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneRecord(record Record) Record {
	switch v := record.(type) {
	case Question:
		v.Escalation = clonePointer(v.Escalation)
		if v.Escalation != nil {
			v.Escalation.Questions = slices.Clone(v.Escalation.Questions)
			v.Escalation.Options = slices.Clone(v.Escalation.Options)
		}
		return v
	case Amendment:
		v.Citations = slices.Clone(v.Citations)
		v.Upstream = clonePointer(v.Upstream)
		return v
	case Ruling:
		v.Citations = slices.Clone(v.Citations)
		v.Changes = slices.Clone(v.Changes)
		return v
	case TurnRequest:
		v.Resume = clonePointer(v.Resume)
		return v
	case TurnResponse:
		v.Result.Outcome = clonePointer(v.Result.Outcome)
		if v.Result.Outcome != nil {
			v.Result.Outcome.Card = clonePointer(v.Result.Outcome.Card)
		}
		v.Result.ToolCounts = maps.Clone(v.Result.ToolCounts)
		v.Result.Limit = clonePointer(v.Result.Limit)
		v.Classification = clonePointer(v.Classification)
		if v.Classification != nil {
			v.Classification.ToolCounts = maps.Clone(v.Classification.ToolCounts)
		}
		v.Stop = clonePointer(v.Stop)
		return v
	case Status:
		v.Agents = slices.Clone(v.Agents)
		return v
	case PriorityChange:
		v.Order = slices.Clone(v.Order)
		return v
	case Image:
		v.Data = slices.Clone(v.Data)
		return v
	case Document, Transition, Agent, Cost, ImageReference, nil:
		return record
	default:
		panic(fmt.Sprintf("unsupported cached record %T", record))
	}
}

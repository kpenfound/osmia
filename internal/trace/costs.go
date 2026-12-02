package trace

// Costs returns cost records from the project and its live workstreams.
// It fails on damaged records rather than report a partial total.
func (r *Repository) Costs() ([]Cost, error) {
	out, err := Read[Cost](r, "")
	if err != nil {
		return nil, err
	}
	streams, err := r.Workstreams()
	if err != nil {
		return nil, err
	}
	for _, stream := range streams {
		costs, err := Read[Cost](r, stream)
		if err != nil {
			retired, checked := r.retiredRead(stream, err)
			if retired {
				continue
			}
			return nil, checked
		}
		out = append(out, costs...)
	}
	return out, nil
}

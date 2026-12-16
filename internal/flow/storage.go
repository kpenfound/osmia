package flow

// ProjectStorage is the storage status shown to the owner. Decision identifies
// the inbox card that holds the private repair details.
type ProjectStorage struct {
	State    string `json:"state"`
	Message  string `json:"message"`
	Repair   string `json:"repair,omitempty"`
	Decision string `json:"decision,omitempty"`
}

// ManagedStorage describes a project that can use its own repository.
func ManagedStorage(upgraded bool) ProjectStorage {
	status := ProjectStorage{State: "managed", Message: "On Osmia’s storage."}
	if upgraded {
		status.Message += " The old checkout is no longer used and may be removed."
	}
	return status
}

// Held reports whether the project is waiting for its repository.
func (s ProjectStorage) Held() bool {
	return s.State == "upgrading" || s.State == "needs_repair"
}

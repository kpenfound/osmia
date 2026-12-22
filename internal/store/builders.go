package store

import "encoding/json"

// BuilderHost identifies an advertised native environment and its worker policy.
type BuilderHost struct {
	Worker      string `json:"worker"`
	Platform    string `json:"platform"`
	Environment string `json:"environment"`
	BuilderID   string `json:"builder_id"`
}

// BuilderHosts returns each worker's last advertised native environment, including offline workers.
func (r *Reader) BuilderHosts() (map[string]BuilderHost, error) {
	hosts := map[string]BuilderHost{}
	raw, err := r.Setting("builder-hosts")
	if err == nil && raw != "" {
		err = json.Unmarshal([]byte(raw), &hosts)
	}
	return hosts, err
}

// AdvertiseBuilder replaces a worker's advertisement or withdraws it on a non-native connection.
func (t *Tx) AdvertiseBuilder(worker string, host BuilderHost) error {
	hosts, err := t.Reader().BuilderHosts()
	if err != nil || hosts[worker] == host {
		return err
	}
	if host.Environment == "" {
		delete(hosts, worker)
	} else {
		hosts[worker] = host
	}
	data, err := json.Marshal(hosts)
	if err != nil {
		return err
	}
	return t.SetSetting("builder-hosts", string(data))
}

package stalwart

import (
	"context"
	"encoding/json"
	"errors"
)

// WHAT THE SERVER MAY HOLD IN MEMORY — its definition's limit, and settings
// that keep it within it: Stalwart's own are for a machine it has to itself.
// The store's two sizes are in the file it reads at its start; the rest are
// objects of its API, and hold from its next start. The values were measured
// together, and are changed together.
//
// Decision: docs/decisions/mail.md#the-mail-servers-memory

// The definition's limit in MiB: now, and as AutoPanel wrote it before.
const (
	memoryNow     = 512
	memoryEarlier = 250
)

const (
	storeBuffer = 16 << 20 // what the store gathers before it writes it out
	storeCache  = 32 << 20 // what it keeps of what it has read
	indexTasks  = 1        // how many tasks index new mail at once
	indexBatch  = 10       // messages in one such task
	inTransit   = 64 << 20 // the messages being taken in, together
)

func (Product) Memory() (now, earlier int64) { return memoryNow << 20, memoryEarlier << 20 }

// TuneFile is where Stalwart reads which store it has.
func (Product) TuneFile() string { return "etc/config.json" }

// TuneStart sets the store's two sizes, and leaves the rest of the file's
// settings as they are. A store of another kind than the one Stalwart makes
// for itself is somebody's choice.
func (Product) TuneStart(content []byte) ([]byte, bool) {
	var file map[string]json.RawMessage
	if json.Unmarshal(content, &file) != nil {
		return nil, false
	}
	var kind string
	if json.Unmarshal(file["@type"], &kind) != nil || kind != "RocksDb" {
		return nil, false
	}
	file["bufferSize"], _ = json.Marshal(storeBuffer)
	file["cacheSize"], _ = json.Marshal(storeCache)
	out, err := json.Marshal(file)
	return out, err == nil
}

// tuning are the settings the API takes, by the object each is in.
var tuning = []struct {
	object string
	values map[string]int64
}{
	{"Search", map[string]int64{"maxConcurrentIndexTasks": indexTasks, "indexBatchSize": indexBatch}},
	{"SystemSettings", map[string]int64{"maxBufferedMemory": inTransit}},
}

// Tune sets them. Each object is a request of its own: a server that is ended
// between two has what it was given before.
func (c *Client) Tune(ctx context.Context) error {
	for _, t := range tuning {
		if _, err := c.set(ctx, t.object, map[string]any{"update": map[string]any{"singleton": t.values}}); err != nil {
			return err
		}
	}
	return nil
}

// Tuned reports whether the server has every one of them.
func (c *Client) Tuned(ctx context.Context) (bool, error) {
	for _, t := range tuning {
		props := make([]string, 0, len(t.values))
		for p := range t.values {
			props = append(props, p)
		}
		var got struct {
			List []map[string]json.RawMessage `json:"list"`
		}
		if err := c.call(ctx, "x:"+t.object+"/get", map[string]any{"ids": []string{"singleton"}, "properties": props}, &got); err != nil {
			return false, err
		}
		if len(got.List) != 1 {
			return false, errors.New("mail: x:" + t.object + "/get: not the one object there is")
		}
		for p, want := range t.values {
			var has *int64 // null: Stalwart's own value
			if err := json.Unmarshal(got.List[0][p], &has); err != nil || has == nil || *has != want {
				return false, nil
			}
		}
	}
	return true, nil
}

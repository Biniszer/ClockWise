package events

import (
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
)

type headers struct{ r *kgo.Record }

func (h headers) Get(key string) string {
	for _, x := range h.r.Headers {
		if x.Key == key {
			return string(x.Value)
		}
	}
	return ""
}

func (h headers) Set(key, value string) {
	h.r.Headers = append(h.r.Headers, kgo.RecordHeader{Key: key, Value: []byte(value)})
}

func record(e Event, parent *string, at time.Time) *kgo.Record {
	r := &kgo.Record{Topic: e.Topic, Key: e.Key, Value: e.Payload}
	h := headers{r}
	h.Set("ce_specversion", "1.0")
	h.Set("ce_id", e.ID.String())
	h.Set("ce_type", e.Type)
	h.Set("ce_source", e.Source)
	h.Set("ce_time", at.UTC().Format(time.RFC3339Nano))
	h.Set("content-type", "application/protobuf")
	if parent != nil {
		h.Set("traceparent", *parent)
	}
	return r
}

type Received struct {
	Topic     string
	Partition int32
	Offset    int64
	Key       []byte
	Payload   []byte
	ID        uuid.UUID
	Type      string
	Source    string
	record    *kgo.Record
}

func received(r *kgo.Record) Received {
	h := headers{r}
	id, _ := uuid.Parse(h.Get("ce_id"))
	return Received{
		Topic: r.Topic, Partition: r.Partition, Offset: r.Offset, Key: r.Key, Payload: r.Value,
		ID: id, Type: h.Get("ce_type"), Source: h.Get("ce_source"), record: r,
	}
}

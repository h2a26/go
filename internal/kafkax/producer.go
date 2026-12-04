package kafkax

import (
	"context"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
)

// AutoPartition marks a record whose partition comes from its key. A record with
// Partition >= 0 goes to that partition (dispatch regions, conventions §4).
const AutoPartition int32 = -1

// NewProducer returns an idempotent producer (acks=all) whose partitioner honours an
// explicit Partition and otherwise hashes the key with murmur2, the same as the Java
// client, so every producer of a topic agrees on where a key lives.
func NewProducer(ctx context.Context, c Config, extra ...kgo.Opt) (*kgo.Client, error) {
	opts, err := c.Opts(ctx)
	if err != nil {
		return nil, err
	}
	opts = append(opts,
		kgo.RequiredAcks(kgo.AllISRAcks()),
		kgo.ProducerLinger(5*time.Millisecond),
		kgo.RecordPartitioner(partitioner{keyed: kgo.StickyKeyPartitioner(nil)}),
	)
	return kgo.NewClient(append(opts, extra...)...)
}

type partitioner struct{ keyed kgo.Partitioner }

func (p partitioner) ForTopic(t string) kgo.TopicPartitioner {
	return topicPartitioner{p.keyed.ForTopic(t)}
}

type topicPartitioner struct{ keyed kgo.TopicPartitioner }

func (topicPartitioner) RequiresConsistency(*kgo.Record) bool { return true }

func (p topicPartitioner) Partition(r *kgo.Record, n int) int {
	if r.Partition >= 0 {
		// An explicit partition past the topic's count is a configuration error: the
		// client fails the record rather than it landing somewhere silently wrong.
		return int(r.Partition)
	}
	return p.keyed.Partition(r, n)
}

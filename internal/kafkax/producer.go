package kafkax

import (
	"context"
	"fmt"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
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

// PartitionFor is the partition the producers put key in on a topic of n partitions.
func PartitionFor(key []byte, n int) int {
	return kgo.StickyKeyPartitioner(nil).ForTopic("").Partition(&kgo.Record{Key: key}, n)
}

// PartitionCount reads a topic's partition count from the brokers.
func PartitionCount(ctx context.Context, cl *kgo.Client, topic string) (int, error) {
	req := kmsg.NewPtrMetadataRequest()
	t := kmsg.NewMetadataRequestTopic()
	t.Topic = kmsg.StringPtr(topic)
	req.Topics = append(req.Topics, t)
	resp, err := req.RequestWith(ctx, cl)
	if err != nil {
		return 0, err
	}
	for _, rt := range resp.Topics {
		if rt.Topic != nil && *rt.Topic == topic {
			if err := kerr.ErrorForCode(rt.ErrorCode); err != nil {
				return 0, fmt.Errorf("kafkax: topic %s: %w", topic, err)
			}
			return len(rt.Partitions), nil
		}
	}
	return 0, fmt.Errorf("kafkax: topic %s not found", topic)
}

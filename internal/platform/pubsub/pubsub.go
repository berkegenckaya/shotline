// Package pubsub wraps Google Cloud Pub/Sub: topology setup, a publisher
// with per-key ordering, and the message type consumers receive.
package pubsub

import (
	"context"
	"fmt"
	"sync"

	"cloud.google.com/go/pubsub/v2"
	"cloud.google.com/go/pubsub/v2/apiv1/pubsubpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/berkegenckaya/shotline/internal/messaging"
)

// The dead-letter rules are shared with the other broker adapter.
const (
	DeadLetterTopic     = messaging.DeadLetterTopic
	MaxDeliveryAttempts = messaging.MaxDeliveryAttempts
)

// Subscription describes one consumer of one topic.
type Subscription struct {
	ID    string
	Topic string
}

// EnsureTopology creates topics and subscriptions if they do not exist.
// In production Terraform owns them; this is for local runs and tests.
func EnsureTopology(ctx context.Context, c *pubsub.Client, topics []string, subs []Subscription) error {
	project := c.Project()
	topicName := func(id string) string { return fmt.Sprintf("projects/%s/topics/%s", project, id) }
	subName := func(id string) string { return fmt.Sprintf("projects/%s/subscriptions/%s", project, id) }

	for _, t := range append([]string{DeadLetterTopic}, topics...) {
		_, err := c.TopicAdminClient.CreateTopic(ctx, &pubsubpb.Topic{Name: topicName(t)})
		if err != nil && status.Code(err) != codes.AlreadyExists {
			return fmt.Errorf("create topic %s: %w", t, err)
		}
	}

	all := append([]Subscription{{ID: DeadLetterTopic + ".inspect", Topic: DeadLetterTopic}}, subs...)
	for _, s := range all {
		sub := &pubsubpb.Subscription{
			Name:                  subName(s.ID),
			Topic:                 topicName(s.Topic),
			AckDeadlineSeconds:    30,
			EnableMessageOrdering: true,
			RetryPolicy: &pubsubpb.RetryPolicy{
				MinimumBackoff: durationpb.New(1e9),  // 1s
				MaximumBackoff: durationpb.New(60e9), // 60s
			},
		}
		if s.Topic != DeadLetterTopic {
			sub.DeadLetterPolicy = &pubsubpb.DeadLetterPolicy{
				DeadLetterTopic:     topicName(DeadLetterTopic),
				MaxDeliveryAttempts: MaxDeliveryAttempts,
			}
		}
		_, err := c.SubscriptionAdminClient.CreateSubscription(ctx, sub)
		if err != nil && status.Code(err) != codes.AlreadyExists {
			return fmt.Errorf("create subscription %s: %w", s.ID, err)
		}
	}
	return nil
}

// Publisher publishes to any topic, keeping one ordered publisher per topic.
type Publisher struct {
	client *pubsub.Client

	mu     sync.Mutex
	topics map[string]*pubsub.Publisher
}

// NewPublisher returns a Publisher using client.
func NewPublisher(client *pubsub.Client) *Publisher {
	return &Publisher{client: client, topics: map[string]*pubsub.Publisher{}}
}

func (p *Publisher) topic(id string) *pubsub.Publisher {
	p.mu.Lock()
	defer p.mu.Unlock()
	t, ok := p.topics[id]
	if !ok {
		t = p.client.Publisher(id)
		t.EnableMessageOrdering = true
		p.topics[id] = t
	}
	return t
}

// Publish sends one message and waits for the server to accept it.
func (p *Publisher) Publish(ctx context.Context, topic, orderingKey string, data []byte, attrs map[string]string) error {
	t := p.topic(topic)
	res := t.Publish(ctx, &pubsub.Message{Data: data, Attributes: attrs, OrderingKey: orderingKey})
	if _, err := res.Get(ctx); err != nil {
		// After a failure the client pauses this ordering key so later
		// messages cannot overtake the failed one. We retry from the outbox,
		// which preserves order, so it is safe to resume.
		if orderingKey != "" {
			t.ResumePublish(orderingKey)
		}
		return err
	}
	return nil
}

// Stop flushes and stops all topic publishers.
func (p *Publisher) Stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, t := range p.topics {
		t.Stop()
	}
}

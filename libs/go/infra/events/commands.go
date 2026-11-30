package events

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kgo"
)

const LagMargin = time.Hour

func RepublishCommand(ctx context.Context, pool *pgxpool.Pool, brokers, args []string, sources []Source,
	ensure func(context.Context, *kgo.Client) error) error {
	var topics []string
	flags := flag.NewFlagSet("republish", flag.ContinueOnError)
	flags.Func("topic", "state topic to republish (repeatable, default: all)", func(v string) error {
		topics = append(topics, v)
		return nil
	})
	sinceArg := flags.String("since", "", "publish only keys changed since this RFC 3339 time, or auto (latest change - 7 days)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %v", flags.Args())
	}
	chosen, err := Select(sources, topics)
	if err != nil {
		return err
	}
	if len(chosen) == 0 {
		fmt.Println("no state topics")
		return nil
	}
	var since time.Time
	switch *sinceArg {
	case "":
	case "auto":
		if since, err = AutoSince(ctx, pool, sources); err != nil {
			return err
		}
	default:
		if since, err = time.Parse(time.RFC3339, *sinceArg); err != nil {
			return fmt.Errorf("--since: %w", err)
		}
	}
	client, err := kgo.NewClient(kgo.SeedBrokers(brokers...))
	if err != nil {
		return fmt.Errorf("kafka client: %w", err)
	}
	defer client.Close()
	if err := ensure(ctx, client); err != nil {
		return err
	}
	return Republish(ctx, pool, client, chosen, since)
}

func ResetCommand(ctx context.Context, pool *pgxpool.Pool, brokers, args, consumed []string) error {
	flags := flag.NewFlagSet("reset-offsets", flag.ContinueOnError)
	window := flags.Bool("window", false, "read the new topic over the existing copy, without removing orphans")
	if err := flags.Parse(args); err != nil {
		return err
	}
	topics := flags.Args()
	if len(topics) == 0 {
		return errors.New("usage: reset-offsets [--window] <topic>…")
	}
	for _, t := range topics {
		if !slices.Contains(consumed, t) {
			return fmt.Errorf("%w: %s is not consumed here", ErrUnknownTopic, t)
		}
	}
	for _, t := range topics {
		if err := ResetOffsets(ctx, pool, brokers, t, *window); err != nil {
			return err
		}
		if *window {
			fmt.Printf("%s: offsets reset, the consumer reads the topic over its copy\n", t)
		} else {
			fmt.Printf("%s: offsets reset, rebuild starts with the consumer\n", t)
		}
	}
	return nil
}

func OffsetsCommand(ctx context.Context, pool *pgxpool.Pool, consumed []string) error {
	slices.Sort(consumed)
	for _, t := range consumed {
		var oldest *time.Time
		if err := pool.QueryRow(ctx, `SELECT min(saved_at) FROM consumer_offsets WHERE topic = $1`, t).Scan(&oldest); err != nil {
			return fmt.Errorf("offsets %s: %w", t, err)
		}
		if oldest == nil {
			fmt.Printf("%s\tnever saved\n", t)
			continue
		}
		fmt.Printf("%s\tsaved %s\tsince at most %s\n", t, oldest.UTC().Format(time.RFC3339), oldest.Add(-LagMargin).UTC().Format(time.RFC3339))
	}
	return nil
}

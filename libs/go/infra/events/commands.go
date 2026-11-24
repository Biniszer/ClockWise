package events

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kgo"
)

func RepublishCommand(ctx context.Context, pool *pgxpool.Pool, brokers, args []string, sources []Source,
	ensure func(context.Context, *kgo.Client) error) error {
	var topics []string
	flags := flag.NewFlagSet("republish", flag.ContinueOnError)
	flags.Func("topic", "state topic to republish (repeatable, default: all)", func(v string) error {
		topics = append(topics, v)
		return nil
	})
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
	client, err := kgo.NewClient(kgo.SeedBrokers(brokers...))
	if err != nil {
		return fmt.Errorf("kafka client: %w", err)
	}
	defer client.Close()
	if err := ensure(ctx, client); err != nil {
		return err
	}
	return Republish(ctx, pool, client, chosen)
}

func ResetCommand(ctx context.Context, pool *pgxpool.Pool, brokers, topics, consumed []string) error {
	if len(topics) == 0 {
		return errors.New("usage: reset-offsets <topic>…")
	}
	for _, t := range topics {
		if !slices.Contains(consumed, t) {
			return fmt.Errorf("%w: %s is not consumed here", ErrUnknownTopic, t)
		}
	}
	for _, t := range topics {
		if err := ResetOffsets(ctx, pool, brokers, t); err != nil {
			return err
		}
		fmt.Printf("%s: offsets reset, rebuild starts with the consumer\n", t)
	}
	return nil
}

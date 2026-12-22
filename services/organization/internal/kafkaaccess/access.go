package kafkaaccess

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
)

const iterations = 4096

type User struct {
	Write  []string `json:"write"`
	Read   []string `json:"read"`
	Groups []string `json:"groups"`
}

type Table map[string]User

func Parse(raw []byte) (Table, error) {
	var t Table
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, fmt.Errorf("kafka access table: %w", err)
	}
	return t, nil
}

func (t Table) grants() map[kadm.DescribedACL]bool {
	out := map[kadm.DescribedACL]bool{}
	for user, access := range t {
		allow := func(kind kmsg.ACLResourceType, name string, operations ...kadm.ACLOperation) {
			for _, op := range operations {
				out[kadm.DescribedACL{
					Principal: "User:" + user, Host: "*", Type: kind, Name: name,
					Pattern: kadm.ACLPatternLiteral, Operation: op, Permission: kmsg.ACLPermissionTypeAllow,
				}] = true
			}
		}
		for _, topic := range access.Write {
			allow(kmsg.ACLResourceTypeTopic, topic, kadm.OpCreate, kadm.OpWrite, kadm.OpDescribe)
		}
		for _, topic := range access.Read {
			allow(kmsg.ACLResourceTypeTopic, topic, kadm.OpRead, kadm.OpDescribe)
			allow(kmsg.ACLResourceTypeTopic, topic+".dlq", kadm.OpWrite, kadm.OpDescribe)
		}
		for _, group := range access.Groups {
			allow(kmsg.ACLResourceTypeGroup, group, kadm.OpDescribe)
		}
	}
	return out
}

func (t Table) deadLetters() []string {
	topics := map[string]bool{}
	for _, access := range t {
		for _, topic := range access.Read {
			topics[topic+".dlq"] = true
		}
	}
	return slices.Sorted(maps.Keys(topics))
}

type Change struct {
	Created int
	Deleted int
}

func Apply(ctx context.Context, client *kgo.Client, table Table, passwords map[string]string) (Change, error) {
	admin := kadm.NewClient(client)
	if err := users(ctx, admin, table, passwords); err != nil {
		return Change{}, err
	}
	created, err := admin.CreateTopics(ctx, -1, -1, nil, table.deadLetters()...)
	if err != nil {
		return Change{}, fmt.Errorf("create dead letter topics: %w", err)
	}
	for _, r := range created.Sorted() {
		if r.Err != nil && !errors.Is(r.Err, kerr.TopicAlreadyExists) {
			return Change{}, fmt.Errorf("create topic %s: %w", r.Topic, r.Err)
		}
	}
	wanted := table.grants()
	present, err := current(ctx, client)
	if err != nil {
		return Change{}, err
	}
	var change Change
	for grant := range wanted {
		if present[grant] {
			continue
		}
		acl := kadm.NewACLs().ResourcePatternType(grant.Pattern).Allow(grant.Principal).AllowHosts(grant.Host).Operations(grant.Operation)
		if grant.Type == kmsg.ACLResourceTypeGroup {
			acl.Groups(grant.Name)
		} else {
			acl.Topics(grant.Name)
		}
		results, err := admin.CreateACLs(ctx, acl)
		if err != nil {
			return change, fmt.Errorf("create acl: %w", err)
		}
		for _, r := range results {
			if r.Err != nil {
				return change, fmt.Errorf("create acl %s %s on %s: %w", r.Principal, r.Operation, r.Name, r.Err)
			}
		}
		change.Created++
	}
	for grant := range present {
		if wanted[grant] {
			continue
		}
		if err := remove(ctx, client, grant); err != nil {
			return change, err
		}
		change.Deleted++
	}
	return change, nil
}

func users(ctx context.Context, admin *kadm.Client, table Table, passwords map[string]string) error {
	var upserts []kadm.UpsertSCRAM
	for user := range table {
		if passwords[user] == "" {
			return fmt.Errorf("no kafka password for %s", user)
		}
		upserts = append(upserts, kadm.UpsertSCRAM{User: user, Mechanism: kadm.ScramSha256, Iterations: iterations, Password: passwords[user]})
	}
	results, err := admin.AlterUserSCRAMs(ctx, nil, upserts)
	if err != nil {
		return fmt.Errorf("kafka users: %w", err)
	}
	for user, r := range results {
		if r.Err != nil {
			return fmt.Errorf("kafka user %s: %w", user, r.Err)
		}
	}
	return nil
}

func current(ctx context.Context, client *kgo.Client) (map[kadm.DescribedACL]bool, error) {
	req := kmsg.NewPtrDescribeACLsRequest()
	req.ResourceType = kmsg.ACLResourceTypeAny
	req.ResourcePatternType = kmsg.ACLResourcePatternTypeAny
	req.Operation = kmsg.ACLOperationAny
	req.PermissionType = kmsg.ACLPermissionTypeAny
	resp, err := req.RequestWith(ctx, client)
	if err != nil {
		return nil, fmt.Errorf("list acls: %w", err)
	}
	if err := kerr.ErrorForCode(resp.ErrorCode); err != nil {
		return nil, fmt.Errorf("list acls: %w", err)
	}
	out := map[kadm.DescribedACL]bool{}
	for _, resource := range resp.Resources {
		for _, acl := range resource.ACLs {
			out[kadm.DescribedACL{
				Principal: acl.Principal, Host: acl.Host, Type: resource.ResourceType, Name: resource.ResourceName,
				Pattern: resource.ResourcePatternType, Operation: acl.Operation, Permission: acl.PermissionType,
			}] = true
		}
	}
	return out, nil
}

func remove(ctx context.Context, client *kgo.Client, acl kadm.DescribedACL) error {
	filter := kmsg.NewDeleteACLsRequestFilter()
	filter.ResourceType = acl.Type
	filter.ResourceName = &acl.Name
	filter.ResourcePatternType = acl.Pattern
	filter.Principal = &acl.Principal
	filter.Host = &acl.Host
	filter.Operation = acl.Operation
	filter.PermissionType = acl.Permission
	req := kmsg.NewPtrDeleteACLsRequest()
	req.Filters = append(req.Filters, filter)
	resp, err := req.RequestWith(ctx, client)
	if err != nil {
		return fmt.Errorf("delete acl: %w", err)
	}
	for _, r := range resp.Results {
		if err := kerr.ErrorForCode(r.ErrorCode); err != nil {
			return fmt.Errorf("delete acl %s on %s: %w", acl.Principal, acl.Name, err)
		}
	}
	return nil
}

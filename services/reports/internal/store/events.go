package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
)

const (
	Source              = "reports"
	TopicRequests       = "reports.report-requests"
	TopicResults        = "worktime.report-results"
	TopicPersons        = "organization.persons"
	TopicIdentities     = "organization.identities"
	TopicDepartments    = "organization.departments"
	TopicEmployments    = "organization.employments"
	TopicRoles          = "organization.roles"
	TopicRoleAssignment = "organization.role-assignments"
	TopicAbsences       = "absences.absences"
	TopicClosings       = "worktime.closings"
)

func EnsureTopics(ctx context.Context, client *kgo.Client) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	results, err := kadm.NewClient(client).CreateTopics(ctx, -1, -1, nil, TopicRequests)
	if err != nil {
		return fmt.Errorf("create topics: %w", err)
	}
	for _, r := range results.Sorted() {
		if r.Err != nil && !strings.Contains(r.Err.Error(), "TOPIC_ALREADY_EXISTS") {
			return fmt.Errorf("create topic %s: %w", r.Topic, r.Err)
		}
	}
	return nil
}

package store

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/Biniszer/clockwise/libs/go/infra/scope"
	"github.com/Biniszer/clockwise/services/organization/gen/db"
	"github.com/Biniszer/clockwise/services/organization/internal/badgepdf"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
)

// PersonsOfDepartment lists the persons with an employment active today in the department (and its subtree).
func (s *Store) PersonsOfDepartment(ctx context.Context, department uuid.UUID, subtree bool) ([]uuid.UUID, error) {
	q := db.New(s.pool)
	if _, err := q.GetDepartment(ctx, department); err != nil {
		return nil, notFound("department", department, err)
	}
	all, err := allDepartments(ctx, q)
	if err != nil {
		return nil, err
	}
	today := organization.DateOf(s.now())
	tree := make([]scope.Department, 0, len(all))
	for _, d := range all {
		tree = append(tree, scopeDepartment(d))
	}
	departments := reach(tree, []organization.DepartmentScope{{DepartmentID: department, IncludeSubtree: subtree}}, today)
	var persons []uuid.UUID
	seen := map[uuid.UUID]bool{}
	for _, d := range departments {
		rows, err := q.ListEmploymentsInDepartment(ctx, db.ListEmploymentsInDepartmentParams{
			OnDate: today.Time(), DepartmentID: d.String(), AfterID: uuid.UUID{}, MaxRows: badgepdf.MaxCards + 1,
		})
		if err != nil {
			return nil, fmt.Errorf("employments of %s: %w", d, err)
		}
		for _, r := range rows {
			if !seen[r.PersonID] {
				seen[r.PersonID] = true
				persons = append(persons, r.PersonID)
			}
		}
	}
	return persons, nil
}

// BadgeCards returns a card per person with the newest valid plastic badge; persons without one are counted as skipped.
func (s *Store) BadgeCards(ctx context.Context, persons []uuid.UUID) ([]badgepdf.Card, int, error) {
	q := db.New(s.pool)
	statuses, err := s.keyStatuses(ctx, q)
	if err != nil {
		return nil, 0, err
	}
	cards, skipped := make([]badgepdf.Card, 0, len(persons)), 0
	for _, id := range persons {
		row, err := q.GetPerson(ctx, id)
		if err != nil {
			return nil, 0, notFound("person", id, err)
		}
		badges, err := q.BadgesOfPerson(ctx, id)
		if err != nil {
			return nil, 0, fmt.Errorf("load badges of %s: %w", id, err)
		}
		var newest IssuedBadge
		for _, b := range badges {
			issued := s.withQR(badge(b), statuses[b.KeyID])
			if issued.Carrier == organization.CarrierPlastic && issued.QR != "" && !issued.IssuedAt.Before(newest.IssuedAt) {
				newest = issued
			}
		}
		if newest.QR == "" {
			skipped++
			continue
		}
		p := person(row)
		cards = append(cards, badgepdf.Card{
			FirstName: p.FirstName, LastName: p.LastName, EmployeeNumber: p.EmployeeNumber.Value, QR: newest.QR,
		})
	}
	return cards, skipped, nil
}

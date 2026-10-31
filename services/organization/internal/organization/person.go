package organization

import (
	"net/mail"
	"strings"

	"github.com/google/uuid"
)

type PersonData struct {
	FirstName      string
	LastName       string
	Email          Opt[string]
	EmployeeNumber Opt[string]
}

type AccountState string

const (
	AccountNone    AccountState = "none"
	AccountPending AccountState = "pending"
	AccountInvited AccountState = "invited"
	AccountFailed  AccountState = "failed"
)

type Person struct {
	ID uuid.UUID
	PersonData
	Account      AccountState
	AccountError Opt[string]
	Version      int64
}

func CheckPersonData(p PersonData) (PersonData, error) {
	p.FirstName, p.LastName = strings.TrimSpace(p.FirstName), strings.TrimSpace(p.LastName)
	if p.FirstName == "" || p.LastName == "" {
		return PersonData{}, invalid("firstName and lastName are required")
	}
	if p.Email.Valid {
		if _, err := mail.ParseAddress(p.Email.Value); err != nil {
			return PersonData{}, invalid("email %q is invalid", p.Email.Value)
		}
	}
	if p.EmployeeNumber.Valid {
		p.EmployeeNumber.Value = strings.TrimSpace(p.EmployeeNumber.Value)
		if p.EmployeeNumber.Value == "" {
			return PersonData{}, invalid("employeeNumber must not be blank")
		}
	}
	return p, nil
}

package organization

import (
	"net/mail"
	"regexp"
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
	AccountActive  AccountState = "active"
	AccountBlocked AccountState = "blocked"
)

type Person struct {
	ID uuid.UUID
	PersonData
	Login        Opt[string]
	Account      AccountState
	AccountError Opt[string]
	AccountEmail Opt[string]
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

func CheckEmail(email string) error {
	if a, err := mail.ParseAddress(email); err != nil || a.Address != email || len(email) > 254 {
		return invalid("email %q is invalid", email)
	}
	return nil
}

var loginFormat = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*[a-z0-9]$`)

func CheckLogin(login string) error {
	if len(login) < 3 || len(login) > 64 || !loginFormat.MatchString(login) {
		return invalid("login %q must be 3-64 characters: lowercase letters, digits, dots and hyphens, starting and ending with a letter or digit", login)
	}
	return nil
}

func (s AccountState) HasAccount() bool {
	return s == AccountInvited || s == AccountActive || s == AccountBlocked
}

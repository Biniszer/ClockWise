package idp

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/url"
)

const serviceRole = "ORG_USER_MANAGER"

func (z *Zitadel) EnsureOrganization(ctx context.Context, name string) error {
	var found struct {
		Result []struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	if err := z.call(ctx, http.MethodPost, "/v2/organizations/_search", map[string]any{"queries": []any{map[string]any{
		"nameQuery": map[string]string{"name": name, "method": "TEXT_QUERY_METHOD_EQUALS"},
	}}}, &found); err != nil {
		return fmt.Errorf("search organization: %w", err)
	}
	var id string
	if len(found.Result) > 0 {
		id = found.Result[0].ID
	} else {
		var created struct {
			ID string `json:"organizationId"`
		}
		if err := z.call(ctx, http.MethodPost, "/v2/organizations", map[string]string{"name": name}, &created); err != nil {
			return fmt.Errorf("create organization: %w", err)
		}
		id = created.ID
	}
	if id == "" {
		return errors.New("create organization: empty organizationId")
	}
	if err := z.call(ctx, http.MethodPut, "/admin/v1/orgs/default/"+url.PathEscape(id), nil, nil); err != nil && !notChanged(err) {
		return fmt.Errorf("default organization: %w", err)
	}
	z.mu.Lock()
	z.org, z.tenant = id, id
	z.mu.Unlock()
	return nil
}

func (z *Zitadel) EnsureServiceAccount(ctx context.Context, userID string) error {
	org, err := z.organization(ctx)
	if err != nil {
		return err
	}
	if err := z.call(ctx, http.MethodPost, "/v2/users/new", map[string]any{
		"organizationId": org,
		"userId":         userID,
		"username":       userID,
		"machine":        map[string]string{"name": userID, "accessTokenType": "ACCESS_TOKEN_TYPE_JWT"},
	}, nil); err != nil && !alreadyExists(err) {
		return fmt.Errorf("create service account: %w", err)
	}
	roles := []string{serviceRole}
	err = z.call(ctx, http.MethodPost, "/management/v1/orgs/me/members", map[string]any{"userId": userID, "roles": roles}, nil)
	if alreadyExists(err) {
		err = z.call(ctx, http.MethodPut, "/management/v1/orgs/me/members/"+url.PathEscape(userID), map[string]any{"roles": roles}, nil)
	}
	if err != nil && !notChanged(err) {
		return fmt.Errorf("service account role: %w", err)
	}
	return nil
}

func (z *Zitadel) NewServiceKey(ctx context.Context, userID string) ([]byte, error) {
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, fmt.Errorf("generate service key: %w", err)
	}
	public, err := x509.MarshalPKIXPublicKey(&private.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("encode service key: %w", err)
	}
	id, err := z.AddMachineKey(ctx, userID, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}))
	if err != nil {
		return nil, err
	}
	if err := z.RemoveOtherMachineKeys(ctx, userID, id); err != nil {
		return nil, err
	}
	return json.Marshal(key{KeyID: id, UserID: userID, Key: string(pem.EncodeToMemory(&pem.Block{
		Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(private),
	}))})
}

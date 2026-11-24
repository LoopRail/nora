package blnk

import (
	"context"
	"fmt"
	"net/http"
)

// IdentityService manages identities (the people or organisations balances belong to).
type IdentityService struct{ c *Client }

// IdentityType is "individual" or "organization".
type IdentityType string

const (
	IdentityIndividual   IdentityType = "individual"
	IdentityOrganization IdentityType = "organization"
)

type CreateIdentityRequest struct {
	// IdentityID is optional; if set it must be "idt_" followed by a UUID.
	IdentityID       string         `json:"identity_id,omitempty"`
	IdentityType     IdentityType   `json:"identity_type"`
	OrganizationName string         `json:"organization_name,omitempty"`
	FirstName        string         `json:"first_name,omitempty"`
	LastName         string         `json:"last_name,omitempty"`
	OtherNames       string         `json:"other_names,omitempty"`
	Gender           string         `json:"gender,omitempty"`
	DOB              *Time          `json:"dob,omitempty"`
	EmailAddress     string         `json:"email_address,omitempty"`
	PhoneNumber      string         `json:"phone_number,omitempty"`
	Nationality      string         `json:"nationality,omitempty"`
	Category         string         `json:"category,omitempty"`
	Street           string         `json:"street,omitempty"`
	Country          string         `json:"country,omitempty"`
	State            string         `json:"state,omitempty"`
	PostCode         string         `json:"post_code,omitempty"`
	City             string         `json:"city,omitempty"`
	MetaData         map[string]any `json:"meta_data,omitempty"`
}

// UpdateIdentityRequest carries only the fields to change; empty fields are left alone.
type UpdateIdentityRequest struct {
	OrganizationName string         `json:"organization_name,omitempty"`
	FirstName        string         `json:"first_name,omitempty"`
	LastName         string         `json:"last_name,omitempty"`
	OtherNames       string         `json:"other_names,omitempty"`
	Gender           string         `json:"gender,omitempty"`
	DOB              *Time          `json:"dob,omitempty"`
	EmailAddress     string         `json:"email_address,omitempty"`
	PhoneNumber      string         `json:"phone_number,omitempty"`
	Nationality      string         `json:"nationality,omitempty"`
	Category         string         `json:"category,omitempty"`
	Street           string         `json:"street,omitempty"`
	Country          string         `json:"country,omitempty"`
	State            string         `json:"state,omitempty"`
	PostCode         string         `json:"post_code,omitempty"`
	City             string         `json:"city,omitempty"`
	MetaData         map[string]any `json:"meta_data,omitempty"`
}

// Identity is personal data: do not log it.
type Identity struct {
	IdentityID       string         `json:"identity_id"`
	IdentityType     IdentityType   `json:"identity_type"`
	OrganizationName string         `json:"organization_name"`
	Category         string         `json:"category"`
	FirstName        string         `json:"first_name"`
	LastName         string         `json:"last_name"`
	OtherNames       string         `json:"other_names"`
	Gender           string         `json:"gender"`
	EmailAddress     string         `json:"email_address"`
	PhoneNumber      string         `json:"phone_number"`
	Nationality      string         `json:"nationality"`
	Street           string         `json:"street"`
	Country          string         `json:"country"`
	State            string         `json:"state"`
	PostCode         string         `json:"post_code"`
	City             string         `json:"city"`
	DOB              Time           `json:"dob"`
	CreatedAt        Time           `json:"created_at"`
	MetaData         map[string]any `json:"meta_data,omitempty"`
}

// tokenizable are the fields Blnk can tokenize (names are case-sensitive).
var tokenizable = map[string]bool{
	"FirstName": true, "LastName": true, "OtherNames": true, "EmailAddress": true,
	"PhoneNumber": true, "Street": true, "PostCode": true,
}

func (s *IdentityService) Create(ctx context.Context, req CreateIdentityRequest) (*Identity, error) {
	if req.IdentityType != IdentityIndividual && req.IdentityType != IdentityOrganization {
		return nil, fmt.Errorf("%w: identity_type must be %q or %q", ErrInvalidRequest, IdentityIndividual, IdentityOrganization)
	}
	var out Identity
	if err := s.c.do(ctx, http.MethodPost, "/identities", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *IdentityService) Get(ctx context.Context, identityID string) (*Identity, error) {
	id, err := pathID("identity", identityID)
	if err != nil {
		return nil, err
	}
	var out Identity
	if err := s.c.do(ctx, http.MethodGet, "/identities/"+id, nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Update changes the given fields of an identity.
func (s *IdentityService) Update(ctx context.Context, identityID string, req UpdateIdentityRequest) error {
	id, err := pathID("identity", identityID)
	if err != nil {
		return err
	}
	return s.c.do(ctx, http.MethodPut, "/identities/"+id, nil, req, nil)
}

// TokenizeField replaces a stored personal-data field with a token. field must
// be one of FirstName, LastName, OtherNames, EmailAddress, PhoneNumber, Street, PostCode.
func (s *IdentityService) TokenizeField(ctx context.Context, identityID, field string) error {
	id, err := pathID("identity", identityID)
	if err != nil {
		return err
	}
	if !tokenizable[field] {
		return fmt.Errorf("%w: %q cannot be tokenized", ErrInvalidRequest, field)
	}
	return s.c.do(ctx, http.MethodPost, "/identities/"+id+"/tokenize/"+field, nil, nil, nil)
}

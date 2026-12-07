// Package externalidentity connects evidence established by authenticated
// Gateway runtimes to Core's canonical durable Peer identity service.
package externalidentity

import (
	"context"
	"errors"
	"strings"

	"github.com/Neon-Dolls/neondoll/Core/Peer"
)

type GatewayInstanceID string
type PrincipalID string

var (
	ErrInvalidIdentity = errors.New("external identity: invalid identity")
	ErrUnmapped        = errors.New("external identity: unmapped")
)

type Identity struct {
	GatewayInstanceID GatewayInstanceID `json:"gateway_instance_id"`
	Platform          string            `json:"platform"`
	SubjectID         string            `json:"subject_id"`
}

// PresentedIdentity retains untrusted claims for protocol compatibility. The
// canonical resolver deliberately never consults them.
type PresentedIdentity struct {
	Identity Identity          `json:"identity"`
	Claims   map[string]string `json:"claims,omitempty"`
}

// Principal identifies an authenticated, recognized Peer. Identity conveys
// no technical authority; permission policy is evaluated separately.
type Principal struct {
	ID             PrincipalID            `json:"peer_id"`
	BindingID      string                 `json:"binding_id"`
	Assurance      peer.Assurance         `json:"assurance"`
	Authentication peer.TransportEvidence `json:"authentication_evidence,omitempty"`
}

type Resolver interface {
	Resolve(context.Context, PresentedIdentity) (Principal, error)
}

// ObservationResolver returns the exact Core-observed authentication evidence
// even when no canonical Peer association exists. Trusted Gateway ingress uses
// this reference to let cognition choose ordinary recognition.
type ObservationResolver interface {
	ResolveObservation(context.Context, PresentedIdentity) (Principal, peer.TransportEvidence, error)
}

type PrincipalResolver interface {
	Resolver
	LookupPrincipal(context.Context, PrincipalID) (Principal, error)
}

type PrincipalDirectory interface {
	PrincipalResolver
	ListPrincipals(context.Context) ([]PrincipalRecord, error)
	ValidatePrincipal(context.Context, Principal, string, peer.Assurance) error
	ValidateRoute(context.Context, Identity, PrincipalID, string, peer.Assurance) error
}

type PrincipalRecord struct {
	Principal  Principal  `json:"principal"`
	Identities []Identity `json:"identities,omitempty"`
}

func validatedIdentity(identity Identity) (Identity, error) {
	identity.GatewayInstanceID = GatewayInstanceID(strings.TrimSpace(string(identity.GatewayInstanceID)))
	identity.Platform = strings.TrimSpace(identity.Platform)
	identity.SubjectID = strings.TrimSpace(identity.SubjectID)
	if identity.GatewayInstanceID == "" || identity.Platform == "" || identity.SubjectID == "" {
		return Identity{}, ErrInvalidIdentity
	}
	return identity, nil
}

package satchelfsapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
)

const (
	adminPrefix = "sfa_"
	tokenPrefix = "sft_"
)

// principal is the authenticated caller: an admin, or a token scoped to a group or one bucket.
type principal struct {
	admin         bool
	group, bucket string
	write         bool
}

// newSecret returns a random opaque secret and the hash the node stores for it.
func newSecret(prefix string) (secret string, hash []byte, err error) {
	raw := make([]byte, 32)
	if _, err = rand.Read(raw); err != nil {
		return "", nil, fmt.Errorf("generate secret: %w", err)
	}
	secret = prefix + base64.RawURLEncoding.EncodeToString(raw)
	return secret, hashSecret(secret), nil
}

func hashSecret(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

func unauthorized() error {
	return huma.Error401Unauthorized("missing, invalid, expired or revoked credentials")
}

// authenticate resolves an Authorization: Bearer header; secrets are random, so a hash lookup needs no slow KDF.
func (s *server) authenticate(ctx context.Context, header string) (principal, error) {
	secret, ok := strings.CutPrefix(header, "Bearer ")
	if !ok {
		return principal{}, unauthorized()
	}
	hash := hashSecret(secret)
	switch {
	case strings.HasPrefix(secret, adminPrefix):
		if _, err := s.q.GetAdminByHash(ctx, hash); err != nil {
			return principal{}, lookupErr(err)
		}
		return principal{admin: true, group: "", bucket: "", write: true}, nil
	case strings.HasPrefix(secret, tokenPrefix):
		t, err := s.q.GetTokenByHash(ctx, hash)
		if err != nil {
			return principal{}, lookupErr(err)
		}
		if t.RevokedAt != nil || !t.ExpiresAt.After(time.Now()) {
			return principal{}, unauthorized()
		}
		return principal{admin: false, group: t.GroupName, bucket: ptrOr(t.BucketName, ""), write: t.CanWrite}, nil
	}
	return principal{}, unauthorized()
}

func lookupErr(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return unauthorized()
	}
	return err
}

// adminOnly authenticates and requires an admin credential.
func (s *server) adminOnly(ctx context.Context, header string) error {
	p, err := s.authenticate(ctx, header)
	if err == nil && !p.admin {
		err = forbidden("admin credential required")
	}
	return err
}

// access authenticates and requires the caller to reach the bucket (or the whole group when bucket is empty).
func (s *server) access(ctx context.Context, header, group, bucket string, write bool) error {
	p, err := s.authenticate(ctx, header)
	if err != nil || p.admin {
		return err
	}
	if p.group != group || (p.bucket != "" && (bucket == "" || p.bucket != bucket)) || (write && !p.write) {
		return forbidden("token does not allow this access")
	}
	return nil
}

// inGroup authenticates and requires an admin or a token of the group, whatever its bucket scope.
func (s *server) inGroup(ctx context.Context, header, group string) error {
	p, err := s.authenticate(ctx, header)
	if err != nil || p.admin {
		return err
	}
	if p.group != group {
		return forbidden("token does not allow this access")
	}
	return nil
}

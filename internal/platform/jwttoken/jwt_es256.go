package jwttoken

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	platformconstant "github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/constant"
	internalshareddto "github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/dto"
)

// KeyIDHeader is the JWT header naming the key a token was signed with
// (decision 0044).
const KeyIDHeader = "kid"

// ErrUnknownKeyID is a token whose kid names none of the keys this maker
// verifies with: a key dropped after a rotation, or a forged header.
var ErrUnknownKeyID = errors.New("token signed with an unknown key")

type MakerES256 struct {
	privateKey *ecdsa.PrivateKey
	publicKey  *ecdsa.PublicKey
	keyID      string
	// keys are the keys a token's kid may name: the current one and the
	// previous ones (decision 0044).
	keys     map[string]*ecdsa.PublicKey
	clientID string
	issuer   string
	now      func() time.Time
}

// NewTokenMakerES256 builds the token maker (decision 0044). privateKey signs
// every new token and puts its key id in the kid header; publicKey must be
// its public half. previous are the public keys of earlier signing keys: a
// token whose kid names one of them still verifies, so a planned rotation
// signs nobody out; a leak rotates with none. A token without a kid (issued
// before key ids) is checked against the current key only, so the first
// rotation ends those. clientID becomes the `aud` claim and issuer the `iss`
// claim; both are checked on verify. Every key must be P-256 (ES256), and no
// two may be the same key.
func NewTokenMakerES256(privateKey *ecdsa.PrivateKey, publicKey *ecdsa.PublicKey, previous []*ecdsa.PublicKey, clientID, issuer string) (M, error) {
	if privateKey == nil || publicKey == nil {
		return nil, errors.New("jwt keys: the private and the public key are both required")
	}
	if privateKey.Curve != elliptic.P256() {
		return nil, errors.New("jwt keys: the private key is not a P-256 key (ES256)")
	}
	if !publicKey.Equal(&privateKey.PublicKey) {
		return nil, errors.New("jwt keys: the public key is not the private key's public half")
	}
	keyID, err := KeyID(publicKey)
	if err != nil {
		// defensive: publicKey is the P-256 private key's public half
		return nil, fmt.Errorf("jwt keys: current public key: %w", err)
	}

	keys := map[string]*ecdsa.PublicKey{keyID: publicKey}
	for i, key := range previous {
		id, err := KeyID(key)
		if err != nil {
			return nil, fmt.Errorf("jwt keys: previous public key %d: %w", i+1, err)
		}
		if _, dup := keys[id]; dup {
			return nil, fmt.Errorf("jwt keys: previous public key %d (%s) is the current key or listed twice", i+1, id)
		}
		keys[id] = key
	}

	return &MakerES256{
		privateKey: privateKey,
		publicKey:  publicKey,
		keyID:      keyID,
		keys:       keys,
		clientID:   clientID,
		issuer:     issuer,
		now:        time.Now,
	}, nil
}

// KeyID is a public key's id in a token's kid header (decision 0044): the
// first 16 hex characters of the SHA-256 of its DER (PKIX) encoding, so it
// follows from the key itself and needs no configuration. The key must be
// P-256.
func KeyID(key *ecdsa.PublicKey) (string, error) {
	if key == nil {
		return "", errors.New("no key")
	}
	if key.Curve != elliptic.P256() {
		return "", errors.New("not a P-256 key (ES256)")
	}
	der, err := x509.MarshalPKIXPublicKey(key)
	if err != nil {
		// defensive: a P-256 public key always marshals
		return "", err
	}
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])[:16], nil
}

// sign signs claims with the current key, its id in the kid header.
func (maker *MakerES256) sign(claims jwt.MapClaims) (string, error) {
	token := jwt.NewWithClaims(jwt.SigningMethodES256, claims)
	token.Header[KeyIDHeader] = maker.keyID
	return token.SignedString(maker.privateKey)
}

func (maker *MakerES256) CreateToken(user internalshareddto.User, sessionID uuid.UUID, accessTokenDuration, refreshTokenDuration time.Duration) (Pair, error) {
	accessToken, accessExp, err := maker.GenerateAccessToken(user, sessionID, accessTokenDuration)
	if err != nil {
		return Pair{}, err
	}

	now := maker.now()
	refreshExp := now.Add(refreshTokenDuration)
	refreshID := uuid.New()
	refreshClaims := jwt.MapClaims{
		platformconstant.SubKey:            user.ID,
		platformconstant.TokenTypeKey:      platformconstant.TokenTypeRefresh,
		platformconstant.IssuerKey:         maker.issuer,
		platformconstant.AudienceKey:       maker.clientID,
		platformconstant.ExpirationKey:     refreshExp.Unix(),
		platformconstant.IssuedAtKey:       now.Unix(),
		platformconstant.JSONWebTokenIDKey: refreshID.String(),
	}
	refreshToken, err := maker.sign(refreshClaims)
	if err != nil {
		// defensive: the constructor refuses a key that isn't P-256, and the
		// same key just signed the access token
		return Pair{}, fmt.Errorf("sign refresh token: %w", err)
	}

	return Pair{
		AccessToken:           accessToken,
		AccessTokenExpiresAt:  accessExp,
		RefreshToken:          refreshToken,
		RefreshTokenID:        refreshID,
		RefreshTokenExpiresAt: refreshExp,
	}, nil
}

func (maker *MakerES256) GenerateAccessToken(user internalshareddto.User, sessionID uuid.UUID, accessTokenDuration time.Duration) (string, time.Time, error) {
	now := maker.now()
	exp := now.Add(accessTokenDuration)
	claims := jwt.MapClaims{
		platformconstant.SubKey:            user.ID,
		platformconstant.TokenTypeKey:      platformconstant.TokenTypeAccess,
		platformconstant.EmailKey:          user.Email,
		platformconstant.UserNameKey:       user.Name,
		platformconstant.RoleKey:           user.Role.String(),
		platformconstant.IssuerKey:         maker.issuer,
		platformconstant.AudienceKey:       maker.clientID,
		platformconstant.ExpirationKey:     exp.Unix(),
		platformconstant.IssuedAtKey:       now.Unix(),
		platformconstant.JSONWebTokenIDKey: uuid.New().String(),
		platformconstant.SessionIDKey:      sessionID.String(),
	}

	token, err := maker.sign(claims)
	if err != nil {
		// defensive: the constructor refuses a nil key or one that isn't
		// P-256 (a wrong key file)
		return "", time.Time{}, fmt.Errorf("sign access token: %w", err)
	}
	return token, exp, nil
}

func (maker *MakerES256) VerifyAccessToken(tokenString string) (jwt.MapClaims, error) {
	return maker.verify(tokenString, platformconstant.TokenTypeAccess)
}

func (maker *MakerES256) VerifyRefreshToken(tokenString string) (jwt.MapClaims, error) {
	return maker.verify(tokenString, platformconstant.TokenTypeRefresh)
}

// verify checks the signature (ES256 only) with the key the kid names, exp /
// iat, iss, aud, and that the token is of the wanted type and carries a sub
// and a jti.
func (maker *MakerES256) verify(tokenString, wantType string) (jwt.MapClaims, error) {
	token, err := jwt.Parse(
		tokenString,
		maker.verifyingKey,
		jwt.WithValidMethods([]string{jwt.SigningMethodES256.Alg()}),
		jwt.WithIssuer(maker.issuer),
		jwt.WithAudience(maker.clientID),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithTimeFunc(maker.now),
	)
	if err != nil {
		return nil, err
	}

	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok || !token.Valid {
		// defensive: jwt.Parse returns valid MapClaims on success
		return nil, jwt.ErrSignatureInvalid
	}

	if typ, _ := claims[platformconstant.TokenTypeKey].(string); typ != wantType {
		return nil, fmt.Errorf("token type %q, want %q", typ, wantType)
	}
	if jti, _ := claims[platformconstant.JSONWebTokenIDKey].(string); jti == "" {
		return nil, errors.New("token has no jti claim")
	}
	if _, err = SubjectID(claims); err != nil {
		return nil, err
	}

	return claims, nil
}

// verifyingKey picks the key that checks a token's signature (decision 0044):
// the one its kid names, never a try of every key. A token without a kid was
// issued before key ids, with the key that was current then: it is checked
// against the current key alone, so it verifies only until the first
// rotation. A kid that isn't a string, or names no key here, is refused.
func (maker *MakerES256) verifyingKey(token *jwt.Token) (any, error) {
	raw, ok := token.Header[KeyIDHeader]
	if !ok {
		return maker.publicKey, nil
	}
	kid, _ := raw.(string)
	key, found := maker.keys[kid]
	if !found {
		return nil, ErrUnknownKeyID
	}
	return key, nil
}

// SubjectID reads the `sub` claim as a user id. JSON numbers decode as
// float64, so that's what a parsed token holds.
func SubjectID(claims jwt.MapClaims) (int64, error) {
	sub, ok := claims[platformconstant.SubKey].(float64)
	// A user id is a positive whole number that fits int64: a fraction (1.9
	// would read as user 1) or a value past int64 (its conversion is
	// implementation-defined) is refused.
	if !ok || sub <= 0 || sub != math.Trunc(sub) || sub >= math.MaxInt64 {
		return 0, errors.New("token has no valid sub claim")
	}
	return int64(sub), nil
}

// TokenID reads the `jti` claim as a UUID (every token this maker issues has
// one). The refresh token's jti is its row in refresh_tokens.
func TokenID(claims jwt.MapClaims) (uuid.UUID, error) {
	jti, _ := claims[platformconstant.JSONWebTokenIDKey].(string)
	id, err := uuid.Parse(jti)
	if err != nil {
		return uuid.Nil, fmt.Errorf("token has no valid jti claim: %w", err)
	}
	return id, nil
}

// SessionID reads an access token's `sid` claim as a UUID. A token from before
// sessions existed has none: the caller treats that as an invalid token.
func SessionID(claims jwt.MapClaims) (uuid.UUID, error) {
	sid, _ := claims[platformconstant.SessionIDKey].(string)
	id, err := uuid.Parse(sid)
	if err != nil || id == uuid.Nil {
		return uuid.Nil, fmt.Errorf("token has no valid sid claim: %v", err) //nolint:errorlint // err is nil for uuid.Nil; %w would print %!w(<nil>)
	}
	return id, nil
}

func LoadECPrivateKey(path string) (*ecdsa.PrivateKey, error) {
	data, err := os.ReadFile(filepath.Clean(path)) // path from EC_*_KEY_PATH (operator config), never request input
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("invalid private key PEM")
	}
	return x509.ParseECPrivateKey(block.Bytes)
}

func LoadECPublicKey(path string) (*ecdsa.PublicKey, error) {
	data, err := os.ReadFile(filepath.Clean(path)) // path from EC_*_KEY_PATH (operator config), never request input
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("invalid public key PEM")
	}
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := pub.(*ecdsa.PublicKey)
	if !ok {
		return nil, errors.New("public key is not an ECDSA key")
	}
	return key, nil
}

package jwttoken

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	platformconstant "github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/constant"
	"github.com/stretchr/testify/require"
)

func TestKeyID_U(t *testing.T) {
	key := newTestKey(t)
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	require.NoError(t, err)
	sum := sha256.Sum256(der)
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	require.NoError(t, err)

	testCases := []struct {
		name    string
		key     *ecdsa.PublicKey
		want    string
		wantErr string
	}{
		{name: "the first 16 hex characters of the SHA-256 of the key's DER encoding", key: &key.PublicKey, want: hex.EncodeToString(sum[:])[:16]},
		{name: "no key is an error", key: nil, wantErr: "no key"},
		{name: "a key that isn't P-256 is an error", key: &p384.PublicKey, wantErr: "P-256"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := KeyID(tc.key)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.Empty(t, got)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
			again, err := KeyID(tc.key)
			require.NoError(t, err)
			require.Equal(t, got, again, "the id follows from the key alone")
		})
	}

	other, err := KeyID(&newTestKey(t).PublicKey)
	require.NoError(t, err)
	require.NotEqual(t, hex.EncodeToString(sum[:])[:16], other, "another key has another id")
}

func TestNewTokenMakerES256_U(t *testing.T) {
	key := newTestKey(t)
	old1, old2 := newTestKey(t), newTestKey(t)
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	require.NoError(t, err)

	testCases := []struct {
		name     string
		private  *ecdsa.PrivateKey
		public   *ecdsa.PublicKey
		previous []*ecdsa.PublicKey
		wantErr  string
	}{
		{name: "the pair alone builds", private: key, public: &key.PublicKey},
		{name: "the pair with previous keys builds", private: key, public: &key.PublicKey, previous: []*ecdsa.PublicKey{&old1.PublicKey, &old2.PublicKey}},
		{name: "no private key is refused", private: nil, public: &key.PublicKey, wantErr: "both required"},
		{name: "no public key is refused", private: key, public: nil, wantErr: "both required"},
		{name: "a private key that isn't P-256 is refused", private: p384, public: &p384.PublicKey, wantErr: "not a P-256 key"},
		{name: "a public key of another pair is refused (tokens would never verify)", private: key, public: &old1.PublicKey, wantErr: "not the private key's public half"},
		{name: "a previous key that is the current one is refused", private: key, public: &key.PublicKey,
			previous: []*ecdsa.PublicKey{&old1.PublicKey, &key.PublicKey}, wantErr: "previous public key 2"},
		{name: "a previous key listed twice is refused", private: key, public: &key.PublicKey,
			previous: []*ecdsa.PublicKey{&old1.PublicKey, &old1.PublicKey}, wantErr: "listed twice"},
		{name: "a previous key that isn't P-256 is refused", private: key, public: &key.PublicKey,
			previous: []*ecdsa.PublicKey{&p384.PublicKey}, wantErr: "previous public key 1: not a P-256 key"},
		{name: "a missing previous key is refused", private: key, public: &key.PublicKey,
			previous: []*ecdsa.PublicKey{nil}, wantErr: "previous public key 1: no key"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			m, err := NewTokenMakerES256(tc.private, tc.public, tc.previous, "client", "issuer")
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.Nil(t, m)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, m)
		})
	}
}

// signWithHeader signs a valid access token's claims with key, its kid header
// set to kid (absent when kid is nil).
func signWithHeader(t *testing.T, key *ecdsa.PrivateKey, kid any) string {
	t.Helper()
	now := time.Now()
	token := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
		platformconstant.SubKey:            float64(42),
		platformconstant.TokenTypeKey:      platformconstant.TokenTypeAccess,
		platformconstant.IssuerKey:         "issuer",
		platformconstant.AudienceKey:       "client",
		platformconstant.ExpirationKey:     now.Add(time.Minute).Unix(),
		platformconstant.IssuedAtKey:       now.Unix(),
		platformconstant.JSONWebTokenIDKey: uuid.New().String(),
	})
	if kid != nil {
		token.Header[KeyIDHeader] = kid
	}
	signed, err := token.SignedString(key)
	require.NoError(t, err)
	return signed
}

func TestMakerES256_KeyRotation_U(t *testing.T) {
	oldKey, newKey, droppedKey, olderKey := newTestKey(t), newTestKey(t), newTestKey(t), newTestKey(t)
	oldID, err := KeyID(&oldKey.PublicKey)
	require.NoError(t, err)
	newID, err := KeyID(&newKey.PublicKey)
	require.NoError(t, err)

	before := newTestMaker(t, oldKey, "client", "issuer") // the maker before the rotation
	m, err := NewTokenMakerES256(newKey, &newKey.PublicKey, []*ecdsa.PublicKey{&oldKey.PublicKey}, "client", "issuer")
	require.NoError(t, err)
	after := m.(*MakerES256) // the new key signs, the old one still verifies
	leak, err := NewTokenMakerES256(newKey, &newKey.PublicKey, nil, "client", "issuer")
	require.NoError(t, err)
	twoBack, err := NewTokenMakerES256(newKey, &newKey.PublicKey, []*ecdsa.PublicKey{&oldKey.PublicKey, &olderKey.PublicKey}, "client", "issuer")
	require.NoError(t, err)
	olderPair, err := newTestMaker(t, olderKey, "client", "issuer").CreateToken(testUser, uuid.New(), time.Minute, time.Hour)
	require.NoError(t, err)

	nullKID := signWithHeader(t, newKey, nil)
	parsed, _, err := jwt.NewParser().ParseUnverified(nullKID, jwt.MapClaims{})
	require.NoError(t, err)
	parsed.Header[KeyIDHeader] = nil // "kid": null
	nullKID, err = parsed.SignedString(newKey)
	require.NoError(t, err)

	hs256 := jwt.NewWithClaims(jwt.SigningMethodHS256, parsed.Claims)
	hs256.Header[KeyIDHeader] = newID
	hs256Token, err := hs256.SignedString([]byte("the public key is no HMAC secret"))
	require.NoError(t, err)

	oldPair, err := before.CreateToken(testUser, uuid.New(), time.Minute, time.Hour)
	require.NoError(t, err)
	newPair, err := after.CreateToken(testUser, uuid.New(), time.Minute, time.Hour)
	require.NoError(t, err)

	kidOf := func(t *testing.T, token string) any {
		parsed, _, err := jwt.NewParser().ParseUnverified(token, jwt.MapClaims{})
		require.NoError(t, err)
		return parsed.Header[KeyIDHeader]
	}

	testCases := []struct {
		name      string
		maker     M
		verify    func(M, string) (jwt.MapClaims, error)
		token     string
		wantErrIs error
	}{
		{name: "a planned rotation: the old key's access token still verifies", maker: after, verify: M.VerifyAccessToken, token: oldPair.AccessToken},
		{name: "a planned rotation: the old key's refresh token still verifies", maker: after, verify: M.VerifyRefreshToken, token: oldPair.RefreshToken},
		{name: "the new key's tokens verify", maker: after, verify: M.VerifyAccessToken, token: newPair.AccessToken},
		{name: "a leak rotates without a previous key: the old key's tokens stop at once", maker: leak, verify: M.VerifyRefreshToken,
			token: oldPair.RefreshToken, wantErrIs: ErrUnknownKeyID},
		{name: "a kid naming a key that was dropped is refused", maker: after, verify: M.VerifyAccessToken,
			token: signWithHeader(t, droppedKey, "0123456789abcdef"), wantErrIs: ErrUnknownKeyID},
		{name: "a token from before key ids, signed by the current key, verifies", maker: before, verify: M.VerifyAccessToken,
			token: signWithHeader(t, oldKey, nil)},
		{name: "a token from before key ids is checked against the current key only: the first rotation ends it", maker: after,
			verify: M.VerifyAccessToken, token: signWithHeader(t, oldKey, nil), wantErrIs: jwt.ErrTokenSignatureInvalid},
		{name: "a kid naming a previous key with another key's signature is refused (the kid picks the key, no fallback)",
			maker: after, verify: M.VerifyAccessToken, token: signWithHeader(t, newKey, oldID), wantErrIs: jwt.ErrTokenSignatureInvalid},
		{name: "a kid naming the current key, signed by a stranger, is refused", maker: after, verify: M.VerifyAccessToken,
			token: signWithHeader(t, droppedKey, newID), wantErrIs: jwt.ErrTokenSignatureInvalid},
		{name: "an empty kid is refused", maker: after, verify: M.VerifyAccessToken, token: signWithHeader(t, newKey, ""), wantErrIs: ErrUnknownKeyID},
		{name: "a kid that isn't a string is refused", maker: after, verify: M.VerifyAccessToken, token: signWithHeader(t, newKey, 7), wantErrIs: ErrUnknownKeyID},
		{name: "a kid that is JSON null is refused, not read as a token without a kid", maker: after, verify: M.VerifyAccessToken,
			token: nullKID, wantErrIs: ErrUnknownKeyID},
		{name: "a known kid with another algorithm is refused before any key is picked", maker: after, verify: M.VerifyAccessToken,
			token: hs256Token, wantErrIs: jwt.ErrTokenSignatureInvalid},
		{name: "the second of two previous keys still verifies its tokens", maker: twoBack, verify: M.VerifyRefreshToken, token: olderPair.RefreshToken},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			claims, err := tc.verify(tc.maker, tc.token)
			if tc.wantErrIs != nil {
				require.ErrorIs(t, err, tc.wantErrIs)
				require.Nil(t, claims)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, claims)
		})
	}

	t.Run("every token carries the id of the key that signed it", func(t *testing.T) {
		require.Equal(t, oldID, kidOf(t, oldPair.AccessToken))
		require.Equal(t, oldID, kidOf(t, oldPair.RefreshToken))
		require.Equal(t, newID, kidOf(t, newPair.AccessToken))
		require.Equal(t, newID, kidOf(t, newPair.RefreshToken))
		access, _, err := after.GenerateAccessToken(testUser, uuid.New(), time.Minute)
		require.NoError(t, err)
		require.Equal(t, newID, kidOf(t, access))
	})
}

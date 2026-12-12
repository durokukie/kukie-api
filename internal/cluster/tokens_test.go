package cluster

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	awsv2 "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/store"
	"github.com/durokukie/kukie-api/internal/testsupport"
)

// EKS·OKE 토큰을 가짜 STS·가짜 identity domain 으로 본다 (Kotlin EksTokenSigner·OkeTokenSigner·HttpOciAccessGateway 의 규칙).

type fakeIdentity struct{ teams, domains []string }

func (f *fakeIdentity) Issue(team uuid.UUID) (string, error) {
	f.teams = append(f.teams, team.String())
	return "kukie-oidc-token", nil
}

func (f *fakeIdentity) IssueForOCI(team uuid.UUID, domain string) (string, error) {
	f.teams, f.domains = append(f.teams, team.String()), append(f.domains, domain)
	return "kukie-oci-token", nil
}

func seedTeam(t *testing.T, pool *pgxpool.Pool) (team, user uuid.UUID) {
	ctx := context.Background()
	team, user = uuid.New(), uuid.New()
	_, err := pool.Exec(ctx, `insert into tbl_user (id, name, email, created_at, updated_at) values ($1, 'u', $2, now(), now())`, user, user.String()+"@kukie.test")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `insert into tbl_team (id, name, created_at, updated_at) values ($1, 't', now(), now())`, team)
	require.NoError(t, err)
	return team, user
}

func TestEKSTokens(t *testing.T) {
	testsupport.SkipIfShort(t)
	pool := testsupport.Postgres(t)
	team, user := seedTeam(t, pool)
	externalID := "ext-" + uuid.NewString()[:8]
	_, err := pool.Exec(context.Background(), `insert into tbl_aws_connection (id, team_id, external_id, created_by, created_at, updated_at) values ($1, $2, $3, $4, now(), now())`,
		uuid.New(), team, externalID, user)
	require.NoError(t, err)

	var calls atomic.Int32
	var form url.Values
	expiration := "2030-01-01T00:00:00Z"
	stsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		form, _ = url.ParseQuery(string(raw))
		w.Header().Set("Content-Type", "text/xml")
		_, _ = fmt.Fprintf(w, `<AssumeRoleWithWebIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><AssumeRoleWithWebIdentityResult>`+
			`<Credentials><AccessKeyId>ASIAEXAMPLE</AccessKeyId><SecretAccessKey>secret</SecretAccessKey><SessionToken>session-token</SessionToken>`+
			`<Expiration>%s</Expiration></Credentials></AssumeRoleWithWebIdentityResult></AssumeRoleWithWebIdentityResponse>`, expiration)
	}))
	defer stsServer.Close()
	identity := &fakeIdentity{}
	eks := NewEKSTokens(store.New(pool), identity, "ap-northeast-2", func(o *sts.Options) { o.BaseEndpoint = awsv2.String(stsServer.URL) })
	stored := map[string]string{"type": "eks", "accountId": "123456789012", "externalId": externalID, "region": "us-west-2", "clusterName": "prod"}
	ctx := context.Background()

	t.Run("그 팀의 OIDC 토큰으로 역할을 맡고 get-token 과 같은 토큰을 만든다", func(t *testing.T) {
		token, err := eks.Token(ctx, store.TblCluster{}, stored)
		require.NoError(t, err)

		assert.Equal(t, "AssumeRoleWithWebIdentity", form.Get("Action"))
		assert.Equal(t, "arn:aws:iam::123456789012:role/KukieAccess-"+externalID, form.Get("RoleArn"))
		assert.Equal(t, externalID, form.Get("RoleSessionName"))
		assert.Equal(t, "kukie-oidc-token", form.Get("WebIdentityToken"))
		assert.Equal(t, "900", form.Get("DurationSeconds"))
		assert.Equal(t, []string{team.String()}, identity.teams)

		require.True(t, strings.HasPrefix(token, "k8s-aws-v1."))
		assert.NotContains(t, token, "=", "패딩 없음")
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(token, "k8s-aws-v1."))
		require.NoError(t, err)
		u, err := url.Parse(string(raw))
		require.NoError(t, err)
		q := u.Query()
		assert.Equal(t, "sts.us-west-2.amazonaws.com", u.Host)
		assert.Equal(t, "GetCallerIdentity", q.Get("Action"))
		assert.Equal(t, "2011-06-15", q.Get("Version"))
		assert.Equal(t, "60", q.Get("X-Amz-Expires"))
		assert.Equal(t, "AWS4-HMAC-SHA256", q.Get("X-Amz-Algorithm"))
		assert.Equal(t, "host;x-k8s-aws-id", q.Get("X-Amz-SignedHeaders"))
		assert.Equal(t, "session-token", q.Get("X-Amz-Security-Token"))
		assert.Regexp(t, regexp.MustCompile(`^ASIAEXAMPLE/\d{8}/us-west-2/sts/aws4_request$`), q.Get("X-Amz-Credential"))
		assert.Len(t, q.Get("X-Amz-Signature"), 64)
	})

	t.Run("세션은 만료 5분 전까지 다시 쓴다", func(t *testing.T) {
		before := calls.Load()
		_, err := eks.Token(ctx, store.TblCluster{}, stored)
		require.NoError(t, err)
		assert.Equal(t, before, calls.Load())

		eks.now = func() time.Time { return time.Date(2029, 12, 31, 23, 56, 0, 0, time.UTC) }
		_, err = eks.Token(ctx, store.TblCluster{}, stored)
		require.NoError(t, err)
		assert.Equal(t, before+1, calls.Load(), "만료 4분 전이면 새로 맡는다")
	})

	t.Run("연결이 없거나 EKS 자격 정보가 아니면 STS 를 부르지 않는다", func(t *testing.T) {
		before := calls.Load()
		other := map[string]string{"type": "eks", "accountId": "1", "externalId": "missing", "region": "r", "clusterName": "c"}
		_, err := eks.Token(ctx, store.TblCluster{}, other)
		assert.ErrorIs(t, err, ErrAWSRoleNotAssumable)
		_, err = eks.Token(ctx, store.TblCluster{}, map[string]string{"token": "abc"})
		assert.Error(t, err)
		assert.Equal(t, before, calls.Load())
	})
}

func TestOKETokens(t *testing.T) {
	testsupport.SkipIfShort(t)
	pool := testsupport.Postgres(t)
	team, user := seedTeam(t, pool)
	cipher, err := NewCipher(testKey)
	require.NoError(t, err)
	secret, err := cipher.Encrypt(map[string]string{"clientSecret": "s3cret"})
	require.NoError(t, err)

	var exchanges atomic.Int32
	var form url.Values
	var basic string
	var sessionKey *rsa.PublicKey
	upst := func(exp int64) string {
		claims, _ := json.Marshal(map[string]any{"exp": exp})
		return "eyJhbGciOiJSUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(claims) + ".sig"
	}
	exp := time.Now().Add(30 * time.Minute).Unix()
	domain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth2/v1/token" {
			http.NotFound(w, r)
			return
		}
		exchanges.Add(1)
		basic = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		form, _ = url.ParseQuery(string(raw))
		der, _ := base64.StdEncoding.DecodeString(form.Get("public_key"))
		pub, _ := x509.ParsePKIXPublicKey(der)
		sessionKey, _ = pub.(*rsa.PublicKey)
		_ = json.NewEncoder(w).Encode(map[string]string{"token": upst(exp)})
	}))
	defer domain.Close()
	_, err = pool.Exec(context.Background(), `insert into tbl_oci_connection (id, team_id, created_by, tenancy_id, home_region, regions, domain_url, compartment_id,
		service_user_id, client_id, client_secret, trust_id, connected_at, created_at, updated_at)
		values ($1, $2, $3, 'ocid1.tenancy.oc1..aaa', 'ap-chuncheon-1', 'ap-chuncheon-1', $4, 'ocid1.compartment', 'ocid1.user', 'client-id', $5, 'trust', now(), now(), now())`,
		uuid.New(), team, user, domain.URL+"/", secret)
	require.NoError(t, err)

	identity := &fakeIdentity{}
	oke := NewOCIGateway(store.New(pool), cipher, identity, DefaultOCIEndpoints, slog.New(slog.NewTextHandler(io.Discard, nil)))
	cluster := store.TblCluster{TeamID: team}
	stored := map[string]string{"type": "oke", "tenancyId": "ocid1.tenancy.oc1..aaa", "region": "ap-chuncheon-1", "clusterId": "ocid1.cluster.oc1.ap-chuncheon-1.xyz"}
	ctx := context.Background()

	t.Run("세션 키와 OIDC 토큰을 UPST 로 맞바꾸고 generate-token 과 같은 토큰을 만든다", func(t *testing.T) {
		token, err := oke.Token(ctx, cluster, stored)
		require.NoError(t, err)

		assert.Equal(t, "Basic "+base64.StdEncoding.EncodeToString([]byte("client-id:s3cret")), basic)
		assert.Equal(t, "urn:ietf:params:oauth:grant-type:token-exchange", form.Get("grant_type"))
		assert.Equal(t, "urn:oci:token-type:oci-upst", form.Get("requested_token_type"))
		assert.Equal(t, "kukie-oci-token", form.Get("subject_token"))
		assert.Equal(t, "jwt", form.Get("subject_token_type"))
		assert.Equal(t, []string{domain.URL + "/"}, identity.domains, "aud 는 고객 identity domain 주소")
		require.NotNil(t, sessionKey)
		assert.Equal(t, 2048, sessionKey.N.BitLen())

		raw, err := base64.URLEncoding.DecodeString(token)
		require.NoError(t, err, "패딩 있는 base64url")
		u, err := url.Parse(string(raw))
		require.NoError(t, err)
		assert.Equal(t, "containerengine.ap-chuncheon-1.oraclecloud.com", u.Host)
		assert.Equal(t, "/cluster_request/ocid1.cluster.oc1.ap-chuncheon-1.xyz", u.Path)
		date, authorization := u.Query().Get("date"), u.Query().Get("authorization")
		_, err = time.Parse(http.TimeFormat, date)
		require.NoError(t, err, date)
		assert.Contains(t, authorization, `algorithm="rsa-sha256",headers="date (request-target) host",keyId="ST$`+upst(exp)+`"`)
		assert.True(t, strings.HasSuffix(authorization, `",version="1"`))

		// 받은 세션 공개 키로 서명을 확인한다
		signature, err := base64.StdEncoding.DecodeString(regexp.MustCompile(`signature="([^"]+)"`).FindStringSubmatch(authorization)[1])
		require.NoError(t, err)
		signing := "date: " + date + "\n(request-target): get /cluster_request/ocid1.cluster.oc1.ap-chuncheon-1.xyz\nhost: containerengine.ap-chuncheon-1.oraclecloud.com"
		digest := sha256.Sum256([]byte(signing))
		assert.NoError(t, rsa.VerifyPKCS1v15(sessionKey, crypto.SHA256, digest[:], signature))
	})

	t.Run("세션은 만료 5분 전까지 다시 쓰고, exp 는 1시간까지만 믿는다", func(t *testing.T) {
		before := exchanges.Load()
		_, err := oke.Token(ctx, cluster, stored)
		require.NoError(t, err)
		assert.Equal(t, before, exchanges.Load())

		now := time.Now()
		assert.Equal(t, now.Add(ociMaxSession).Unix(), (&OCIGateway{now: func() time.Time { return now }}).expiryOf(upst(now.Add(5*time.Hour).Unix())).Unix())
		assert.Equal(t, now.Add(ociFallbackSession), (&OCIGateway{now: func() time.Time { return now }}).expiryOf("not-a-jwt"))
	})

	t.Run("연결이 없으면 오류", func(t *testing.T) {
		other := map[string]string{"type": "oke", "tenancyId": "ocid1.tenancy.oc1..other", "region": "r", "clusterId": "c"}
		_, err := oke.Token(ctx, cluster, other)
		assert.ErrorIs(t, err, ErrOCIConnectionMissing)
	})

	t.Run("교환이 거절되면 까닭을 담은 오류", func(t *testing.T) {
		deny := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"trust not found"}`))
		}))
		defer deny.Close()
		_, err := oke.exchange(ctx, OCITarget{TeamID: team, DomainURL: deny.URL, ClientID: "c", secret: "s"})
		assert.ErrorContains(t, err, "OCI_TOKEN_EXCHANGE_FAILED: "+ociTokenExchangeFailedMessage+" (OCI: invalid_grant: trust not found)")
	})
}

// Kotlin AwsClusterIntegrationTest 의 '클러스터 구성 조회' 경우를 가짜 STS·EKS·EC2 로 본다.
func TestEKSDescribeSetup(t *testing.T) {
	testsupport.SkipIfShort(t)
	pool := testsupport.Postgres(t)
	team, user := seedTeam(t, pool)
	externalID := "ext-" + uuid.NewString()[:8]
	_, err := pool.Exec(context.Background(), `insert into tbl_aws_connection (id, team_id, external_id, created_by, created_at, updated_at) values ($1, $2, $3, $4, now(), now())`,
		uuid.New(), team, externalID, user)
	require.NoError(t, err)

	var mode string // "", "v2"(인벤토리 거절), "missing"(클러스터 없음), "deny-role"(역할 거절), "oidc"(발급자 못 읽음)
	aws := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(raw))
		jsonReply := func(status int, errType, body string) {
			w.Header().Set("Content-Type", "application/json")
			if errType != "" {
				w.Header().Set("X-Amzn-Errortype", errType)
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
		switch {
		case form.Get("Action") == "AssumeRoleWithWebIdentity":
			w.Header().Set("Content-Type", "text/xml")
			switch mode {
			case "deny-role":
				w.WriteHeader(403)
				_, _ = io.WriteString(w, `<ErrorResponse><Error><Type>Sender</Type><Code>AccessDenied</Code><Message>no</Message></Error></ErrorResponse>`)
			case "oidc":
				w.WriteHeader(400)
				_, _ = io.WriteString(w, `<ErrorResponse><Error><Type>Sender</Type><Code>IDPCommunicationError</Code><Message>jwks</Message></Error></ErrorResponse>`)
			default:
				_, _ = io.WriteString(w, `<AssumeRoleWithWebIdentityResponse><AssumeRoleWithWebIdentityResult><Credentials><AccessKeyId>ASIA</AccessKeyId>`+
					`<SecretAccessKey>s</SecretAccessKey><SessionToken>t</SessionToken><Expiration>2030-01-01T00:00:00Z</Expiration></Credentials>`+
					`</AssumeRoleWithWebIdentityResult></AssumeRoleWithWebIdentityResponse>`)
			}
		case form.Get("Action") == "DescribeSubnets":
			w.Header().Set("Content-Type", "text/xml")
			_, _ = io.WriteString(w, `<DescribeSubnetsResponse xmlns="http://ec2.amazonaws.com/doc/2016-11-15/"><subnetSet>`+
				`<item><subnetId>subnet-c</subnetId><availabilityZone>ap-northeast-2c</availabilityZone><cidrBlock>10.60.64.0/19</cidrBlock></item>`+
				`<item><subnetId>subnet-a</subnetId><availabilityZone>ap-northeast-2a</availabilityZone><cidrBlock>10.60.0.0/19</cidrBlock></item>`+
				`</subnetSet></DescribeSubnetsResponse>`)
		case r.URL.Path == "/clusters/prod":
			if mode == "missing" {
				jsonReply(404, "ResourceNotFoundException", `{"message":"No cluster found"}`)
				return
			}
			jsonReply(200, "", `{"cluster":{"name":"prod","version":"1.31","platformVersion":"eks.12",`+
				`"resourcesVpcConfig":{"vpcId":"vpc-1","endpointPublicAccess":true,"endpointPrivateAccess":false},`+
				`"kubernetesNetworkConfig":{"serviceIpv4Cidr":"172.20.0.0/16"}}}`)
		case r.URL.Path == "/clusters/prod/addons" && mode == "v2":
			jsonReply(403, "AccessDeniedException", `{"message":"not authorized"}`)
		case r.URL.Path == "/clusters/prod/addons":
			jsonReply(200, "", `{"addons":["vpc-cni","coredns","gone"]}`)
		case r.URL.Path == "/clusters/prod/addons/gone":
			jsonReply(404, "ResourceNotFoundException", `{"message":"gone"}`)
		case strings.HasPrefix(r.URL.Path, "/clusters/prod/addons/"):
			name := strings.TrimPrefix(r.URL.Path, "/clusters/prod/addons/")
			jsonReply(200, "", `{"addon":{"addonName":"`+name+`","addonVersion":"v1.19.0-eksbuild.1","status":"ACTIVE"}}`)
		case r.URL.Path == "/clusters/prod/node-groups":
			jsonReply(200, "", `{"nodegroups":["ng-1"]}`)
		case r.URL.Path == "/clusters/prod/node-groups/ng-1":
			jsonReply(200, "", `{"nodegroup":{"nodegroupName":"ng-1","instanceTypes":["t3.large"],"capacityType":"ON_DEMAND",`+
				`"scalingConfig":{"desiredSize":2,"minSize":1,"maxSize":3},"subnets":["subnet-c","subnet-a","subnet-a"]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer aws.Close()
	base := awsv2.String(aws.URL)
	tokens := NewEKSTokens(store.New(pool), &fakeIdentity{}, "ap-northeast-2", func(o *sts.Options) { o.BaseEndpoint = base }).
		WithAWSEndpoints([]func(*eks.Options){func(o *eks.Options) { o.BaseEndpoint = base }}, []func(*ec2.Options){func(o *ec2.Options) { o.BaseEndpoint = base }})
	stored := map[string]string{"type": "eks", "accountId": "123456789012", "externalId": externalID, "region": "ap-northeast-2", "clusterName": "prod"}
	ctx := context.Background()

	t.Run("구성원은 EKS 클러스터의 애드온·노드 그룹·서브넷을 본다", func(t *testing.T) {
		got, err := tokens.DescribeSetup(ctx, stored)
		require.NoError(t, err)
		raw, _ := json.Marshal(got)
		assert.JSONEq(t, `{"status":"ok","kubernetesVersion":"1.31","platformVersion":"eks.12","endpointPublic":true,"endpointPrivate":false,
			"serviceCidr":"172.20.0.0/16",
			"addons":[{"name":"coredns","version":"v1.19.0-eksbuild.1","status":"ACTIVE"},{"name":"vpc-cni","version":"v1.19.0-eksbuild.1","status":"ACTIVE"}],
			"nodegroups":[{"name":"ng-1","instanceTypes":["t3.large"],"capacityType":"ON_DEMAND","desired":2,"min":1,"max":3,"zones":["ap-northeast-2a","ap-northeast-2c"]}],
			"subnets":[{"zone":"ap-northeast-2a","cidr":"10.60.0.0/19"},{"zone":"ap-northeast-2c","cidr":"10.60.64.0/19"}]}`, string(raw))
	})

	t.Run("템플릿 v3 이전 역할이면 버전만 주고 권한이 필요하다고 알린다", func(t *testing.T) {
		mode = "v2"
		got, err := tokens.DescribeSetup(ctx, stored)
		require.NoError(t, err)
		assert.Equal(t, "permission_required", got.Status)
		assert.Equal(t, "1.31", *got.KubernetesVersion)
		assert.Equal(t, "172.20.0.0/16", *got.ServiceCidr)
		assert.Empty(t, got.Addons)
		assert.Empty(t, got.Nodegroups)
		assert.Empty(t, got.Subnets)
	})

	t.Run("클러스터가 없으면 EKS_CLUSTER_NOT_FOUND", func(t *testing.T) {
		mode = "missing"
		_, err := tokens.DescribeSetup(ctx, stored)
		assert.ErrorIs(t, err, ErrEKSClusterNotFound)
	})

	t.Run("역할을 맡지 못하면 AWS_ROLE_NOT_ASSUMABLE, 발급자를 못 읽으면 AWS_OIDC_UNREACHABLE", func(t *testing.T) {
		for m, want := range map[string]error{"deny-role": ErrAWSRoleNotAssumable, "oidc": ErrAWSOIDCUnreachable} {
			mode = m
			fresh := NewEKSTokens(store.New(pool), &fakeIdentity{}, "ap-northeast-2", func(o *sts.Options) { o.BaseEndpoint = base; o.RetryMaxAttempts = 1 })
			_, err := fresh.DescribeSetup(ctx, stored)
			assert.ErrorIs(t, err, want, m)
		}
	})
}

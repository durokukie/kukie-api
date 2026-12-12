package cluster

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Kotlin AwsAccessTemplateTest 와 같은 경우.

var templateDefaults = map[string]string{
	"KukieIssuerUrl": "https://durokukie.com/oidc/0190a8c4-0000-7000-8000-000000000001",
	"KukieSubject":   "kukie:team:0190a8c4-0000-7000-8000-000000000001",
	"ExternalId":     "kukie-0123456789abcdef",
}

func TestFillAWSTemplate(t *testing.T) {
	t.Run("있는 Default 는 바꾸고 없으면 Type 뒤에 넣고 나머지 글자는 그대로 둔다", func(t *testing.T) {
		template := `AWSTemplateFormatVersion: "2010-09-09"
Parameters:
  ExternalId:
    Type: String
    AllowedPattern: "^kukie-[a-z0-9]{8,40}$"
  KukieIssuerUrl:
    Type: String
    Default: "https://example.invalid"
    Description: >-
      여러 줄 설명
      Default: 처럼 보이는 줄
  # 주석
  KukieSubject: # 끝 주석
    Description: sub
    Type: String
  AccessLevel:
    Type: String
    Default: "full"
Resources:
  Role:
    Type: AWS::IAM::Role
    Properties:
      Default: 리소스 안의 같은 이름은 건드리지 않는다
`
		got, err := fillAWSTemplate(template, templateDefaults)
		require.NoError(t, err)
		assert.Equal(t, `AWSTemplateFormatVersion: "2010-09-09"
Parameters:
  ExternalId:
    Type: String
    Default: "kukie-0123456789abcdef"
    AllowedPattern: "^kukie-[a-z0-9]{8,40}$"
  KukieIssuerUrl:
    Type: String
    Default: "https://durokukie.com/oidc/0190a8c4-0000-7000-8000-000000000001"
    Description: >-
      여러 줄 설명
      Default: 처럼 보이는 줄
  # 주석
  KukieSubject: # 끝 주석
    Description: sub
    Type: String
    Default: "kukie:team:0190a8c4-0000-7000-8000-000000000001"
  AccessLevel:
    Type: String
    Default: "full"
Resources:
  Role:
    Type: AWS::IAM::Role
    Properties:
      Default: 리소스 안의 같은 이름은 건드리지 않는다
`, got)
	})

	t.Run("템플릿에 없는 파라미터가 있으면 내려주지 않는다", func(t *testing.T) {
		_, err := fillAWSTemplate("Parameters:\n  ExternalId:\n    Type: String\nResources: {}\n", templateDefaults)
		assert.Error(t, err)
	})

	t.Run("YAML 을 깰 수 있는 값은 넣지 않는다", func(t *testing.T) {
		_, err := fillAWSTemplate("Parameters:\n  ExternalId:\n    Type: String\n", map[string]string{"ExternalId": "a\"\nb"})
		assert.Error(t, err)
	})

	t.Run("패턴 값과 빈 값은 넣을 수 있다", func(t *testing.T) {
		template := "Parameters:\n  AllowedNamespaces:\n    Type: String\n    Default: \"kukie-*\"\n" +
			"  GpuClusterPattern:\n    Type: String\n    Default: \"\"\n"
		got, err := fillAWSTemplate(template, map[string]string{"AllowedNamespaces": "team-*", "GpuClusterPattern": ""})
		require.NoError(t, err)
		assert.Equal(t, "Parameters:\n  AllowedNamespaces:\n    Type: String\n    Default: \"team-*\"\n"+
			"  GpuClusterPattern:\n    Type: String\n    Default: \"\"\n", got)
		got, err = fillAWSTemplate(template, map[string]string{"GpuClusterPattern": "gpu-?"})
		require.NoError(t, err)
		assert.Contains(t, got, "    Default: \"gpu-?\"\n")
	})

	t.Run("실제 v7 템플릿의 고른 값 파라미터는 Default 줄만 바뀐다", func(t *testing.T) {
		values := map[string]string{"AccessLevel": "limited", "AllowedNamespaces": "team-*", "GpuNodeControl": "true", "GpuClusterPattern": "gpu-*"}
		got, err := fillAWSTemplate(awsAccessTemplateV7, values)
		require.NoError(t, err)
		filled, original := strings.Split(got, "\n"), strings.Split(awsAccessTemplateV7, "\n")
		require.Len(t, filled, len(original))
		var changed []string
		for i := range filled {
			if filled[i] != original[i] {
				changed = append(changed, filled[i])
			}
		}
		assert.Equal(t, []string{`    Default: "limited"`, `    Default: "team-*"`, `    Default: "true"`, `    Default: "gpu-*"`}, changed)
	})

	t.Run("실제 v7 템플릿에는 세 파라미터의 Type 뒤에 Default 한 줄씩만 들어가고 나머지 줄은 그대로다", func(t *testing.T) {
		teamID := "5f0c2a1e-8b7d-4c3a-9e21-0a1b2c3d4e5f"
		values := map[string]string{"KukieIssuerUrl": "https://durokukie.com/oidc/" + teamID, "KukieSubject": "kukie:team:" + teamID, "ExternalId": "kukie-0123456789abcdef"}
		got, err := fillAWSTemplate(awsAccessTemplateV7, values)
		require.NoError(t, err)
		filled, original := strings.Split(got, "\n"), strings.Split(awsAccessTemplateV7, "\n")
		require.Len(t, filled, len(original)+3)
		var inserted []int
		for name, value := range values {
			typeAt := slices.Index(original, "  "+name+":") + 1
			assert.Equal(t, "    Type: String", original[typeAt])
			for _, l := range original[typeAt : typeAt+4] {
				assert.False(t, strings.HasPrefix(l, "    Default:"), "원본에는 Default 가 없다")
			}
			filledTypeAt := slices.Index(filled, "  "+name+":") + 1
			assert.Equal(t, "    Type: String", filled[filledTypeAt])
			assert.Equal(t, `    Default: "`+value+`"`, filled[filledTypeAt+1])
			inserted = append(inserted, filledTypeAt+1)
		}
		var rest []string
		for i, l := range filled {
			if !slices.Contains(inserted, i) {
				rest = append(rest, l)
			}
		}
		assert.Equal(t, original, rest, "넣은 세 줄을 빼면 원본과 글자 하나까지 같다")
		assert.Regexp(t, regexp.MustCompile(`^https://((dev|oci)\.)?durokukie\.com/oidc/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`), values["KukieIssuerUrl"])
	})
}

func TestStackConsoleURL(t *testing.T) {
	arn := "arn:aws:cloudformation:us-west-2:123456789012:stack/kukie-access-kukie-0123456789abcdef/1b2c3d4e-5f60-11ef-8a1b-0a1b2c3d4e5f"
	assert.Equal(t, "https://us-west-2.console.aws.amazon.com/cloudformation/home?region=us-west-2#/stacks/stackinfo?stackId="+
		"arn%3Aaws%3Acloudformation%3Aus-west-2%3A123456789012%3Astack%2Fkukie-access-kukie-0123456789abcdef%2F1b2c3d4e-5f60-11ef-8a1b-0a1b2c3d4e5f",
		stackConsoleURL(&arn, "kukie-access-kukie-0123456789abcdef", "ap-northeast-2"))
	assert.Equal(t, "https://ap-northeast-2.console.aws.amazon.com/cloudformation/home?region=ap-northeast-2#/stacks?filteringText=kukie-access-x"+
		"&filteringStatus=active&viewNested=true", stackConsoleURL(nil, "kukie-access-x", "ap-northeast-2"))
	other := "not-an-arn"
	assert.Contains(t, stackConsoleURL(&other, "s", "ap-northeast-2"), "#/stacks?filteringText=s")
	assert.Equal(t, "a+b%7E*%2F", javaURLEncode("a b~*/"))
}

// Package mail 은 메일을 보낸다 (Kotlin global/mail/MailClient + Mail*Sender + Thymeleaf 템플릿).
// 보내는 곳은 AWS SES 다. 템플릿은 Kotlin templates/mail/*.html 을 Go html/template 으로 옮긴 것이다.
package mail

import (
	"bytes"
	"context"
	"embed"
	"html/template"
	"log/slog"
	"strconv"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/aws-sdk-go-v2/service/sesv2/types"
)

//go:embed templates/*.html
var files embed.FS

var templates = template.Must(template.ParseFS(files, "templates/*.html"))

// Sender 는 메일 한 통을 보낸다.
type Sender interface {
	Send(ctx context.Context, to, subject, htmlBody string) error
}

// SES 는 AWS SES v2 로 보낸다 (Kotlin MailClient). 자격 증명은 AWS SDK 기본 순서(환경 변수, IRSA 등)로 찾는다.
type SES struct {
	client *sesv2.Client
	from   string
}

// NewSES 를 만든다. from 은 "Kukie <noreply@durokukie.com>" 같은 보내는 주소다 (Kotlin aws.ses.from).
func NewSES(ctx context.Context, region, from string) (*SES, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	if err != nil {
		return nil, err
	}
	return &SES{client: sesv2.NewFromConfig(cfg), from: from}, nil
}

// Send 는 HTML 한 통을 보낸다. 제목·본문은 UTF-8 이다.
func (s *SES) Send(ctx context.Context, to, subject, htmlBody string) error {
	utf8 := func(v string) *types.Content {
		return &types.Content{Data: aws.String(v), Charset: aws.String("UTF-8")}
	}
	_, err := s.client.SendEmail(ctx, &sesv2.SendEmailInput{
		FromEmailAddress: aws.String(s.from),
		Destination:      &types.Destination{ToAddresses: []string{to}},
		Content: &types.EmailContent{Simple: &types.Message{
			Subject: utf8(subject),
			Body:    &types.Body{Html: utf8(htmlBody)},
		}},
	})
	return err
}

// Log 는 보내지 않고 받는 사람·제목만 남긴다 (시험·로컬용). 코드나 링크는 비밀이라 남기지 않는다.
type Log struct{ Logger *slog.Logger }

// Send 는 로그만 남긴다.
func (l Log) Send(ctx context.Context, to, subject, _ string) error {
	l.Logger.InfoContext(ctx, "메일을 보내지 않고 로그만 남깁니다", "subject", subject, "domain", domainOf(to))
	return nil
}

func domainOf(email string) string {
	for i := len(email) - 1; i >= 0; i-- {
		if email[i] == '@' {
			return email[i+1:]
		}
	}
	return ""
}

func render(name, title, preheader string, data any) (string, error) {
	var content bytes.Buffer
	if err := templates.ExecuteTemplate(&content, name+".html", data); err != nil {
		return "", err
	}
	var out bytes.Buffer
	err := templates.ExecuteTemplate(&out, "layout.html", struct {
		Title, Preheader string
		Content          template.HTML
	}{title, preheader, template.HTML(content.String())}) //nolint:gosec // 우리 템플릿을 실행한 결과다
	return out.String(), err
}

// VerificationCode 는 가입 인증 코드 메일이다 (Kotlin MailVerificationCodeSender).
func VerificationCode(code string, expirationMinutes int) (subject, body string, err error) {
	body, err = render("verification-code", "인증 코드 안내",
		itoa(expirationMinutes)+"분간 유효합니다. 회원가입 화면에 아래 6자리 코드를 입력해 주세요.",
		map[string]any{"Code": code, "ExpirationMinutes": expirationMinutes})
	return "[kukie] 이메일 인증 코드입니다.", body, err
}

// PasswordResetCode 는 비밀번호 재설정 코드 메일이다 (Kotlin MailPasswordResetCodeSender).
func PasswordResetCode(code string, expirationMinutes int) (subject, body string, err error) {
	body, err = render("password-reset-code", "비밀번호 재설정 안내",
		"재설정 코드는 "+itoa(expirationMinutes)+"분간 유효합니다. 비밀번호 재설정 화면에 아래 6자리 코드를 입력해 주세요.",
		map[string]any{"Code": code, "ExpirationMinutes": expirationMinutes})
	return "[kukie] 비밀번호 재설정 코드입니다.", body, err
}

// TeamInvitation 은 팀 초대 메일이다 (Kotlin MailTeamInvitationSender).
func TeamInvitation(email, teamName, inviterName string, registered bool, expirationDays int, acceptURL string) (subject, body string, err error) {
	body, err = render("team-invitation", "팀 초대 안내",
		inviterName+"님이 "+teamName+" 팀에 초대했습니다. 초대는 "+itoa(expirationDays)+"일간 유효합니다.",
		map[string]any{"Email": email, "TeamName": teamName, "InviterName": inviterName, "Registered": registered,
			"ExpirationDays": expirationDays, "AcceptURL": acceptURL})
	return "[kukie] " + inviterName + "님이 " + teamName + " 팀에 초대했습니다.", body, err
}

func itoa(n int) string { return strconv.Itoa(n) }

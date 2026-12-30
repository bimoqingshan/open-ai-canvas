package auth

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net"
	"net/mail"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"yingce/backend/internal/model"
)

func captureSMTPLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &output
}

func TestEmailDeliveryLogsFailureWithoutSecrets(t *testing.T) {
	output := captureSMTPLogs(t)
	setting := EmailSettingValue{Host: "smtp.example.com", Port: 587, Encryption: "starttls", Username: "smtp-user", Password: "smtp-secret", FromEmail: "sender@example.com"}
	recipient, subject, body := "reader@example.com", "Verification", "Your verification code is 123456."
	secrets := []string{setting.Username, setting.Password, setting.FromEmail, recipient, subject, body, "123456", "\x00" + setting.Username + "\x00" + setting.Password}
	detail := "535 5.7.8 Authentication credentials invalid"
	for _, secret := range secrets {
		detail += " " + secret + " " + base64.StdEncoding.EncodeToString([]byte(secret))
	}
	deliveryErr := errors.New(detail)
	svc := New(nil, nil, func(EmailSettingValue, string, string, string) error { return deliveryErr })
	if err := svc.deliverEmail(setting, EmailDelivery{Recipient: recipient, Mail: OutgoingMail{Subject: subject, Text: body}}); err != deliveryErr {
		t.Fatalf("delivery error was changed: %v", err)
	}
	var entry struct {
		Level, Msg, Host, Encryption, Recipient, Error string
		Port                                           int
	}
	if err := json.Unmarshal(output.Bytes(), &entry); err != nil {
		t.Fatalf("expected exactly one JSON log entry: %v", err)
	}
	if entry.Level != "ERROR" || entry.Msg != "smtp email delivery failed" || entry.Host != setting.Host || entry.Port != setting.Port || entry.Encryption != setting.Encryption || entry.Recipient != maskedEmail(recipient) {
		t.Fatalf("missing SMTP log context: %+v", entry)
	}
	if !strings.Contains(entry.Error, "535 5.7.8 Authentication credentials invalid") {
		t.Fatalf("SMTP failure detail was lost: %q", entry.Error)
	}
	for _, secret := range secrets {
		if strings.Contains(entry.Error, secret) || strings.Contains(entry.Error, base64.StdEncoding.EncodeToString([]byte(secret))) {
			t.Fatalf("SMTP log contains sensitive value %q", secret)
		}
	}
	svc.SetMailSender(func(EmailSettingValue, string, string, string) error { return nil })
	output.Reset()
	if err := svc.deliverEmail(setting, EmailDelivery{Recipient: recipient, Mail: OutgoingMail{Subject: subject, Text: body}}); err != nil || output.Len() != 0 {
		t.Fatalf("successful delivery produced an error/log: %v %s", err, output.String())
	}
}

type smtpExchange struct{ command, reply string }

func startSMTPTestServer(t *testing.T, exchanges []smtpExchange) (int, func() []byte) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	done := make(chan error, 1)
	var message []byte
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()
		if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			done <- err
			return
		}
		reader := textproto.NewReader(bufio.NewReader(conn))
		for _, step := range exchanges {
			if step.command == "." {
				message, err = reader.ReadDotBytes()
				if err != nil {
					done <- err
					return
				}
			} else if step.command != "" {
				line, err := reader.ReadLine()
				if err != nil || !strings.HasPrefix(line, step.command) {
					done <- fmt.Errorf("expected SMTP command %q: %v", step.command, err)
					return
				}
			}
			if _, err := fmt.Fprint(conn, step.reply); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	return listener.Addr().(*net.TCPAddr).Port, func() []byte {
		t.Helper()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("SMTP exchange did not finish")
		}
		return message
	}
}

func TestSMTPRegistrationCodeFollowsDataReply(t *testing.T) {
	const recipient = "member@example.com"
	for _, tc := range []struct {
		name, dataReply string
		accepted        bool
	}{
		{"accepted then quit fails", "250 queued\r\n", true},
		{"rejected at end of data", "554 message rejected\r\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, db := newPasswordResetTestService(t)
			admin := &model.User{ID: "admin", Username: "admin", Role: model.UserRoleAdmin, Status: model.UserStatusActive}
			if err := db.Create(admin).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Create(&model.SystemSetting{Key: registrationSettingKey, ValueJSON: `{"enabled":true}`}).Error; err != nil {
				t.Fatal(err)
			}
			exchanges := []smtpExchange{
				{"", "220 localhost\r\n"}, {"EHLO ", "250 localhost\r\n"},
				{"MAIL FROM:", "250 OK\r\n"}, {"RCPT TO:", "250 OK\r\n"},
				{"DATA", "354 send message\r\n"}, {".", tc.dataReply},
			}
			if tc.accepted {
				exchanges = append(exchanges, smtpExchange{"QUIT", "421 closing " + recipient + "\r\n"})
			}
			port, finish := startSMTPTestServer(t, exchanges)
			if _, err := svc.UpdateEmailSetting(admin, EmailSettingRequest{Enabled: true, Host: "127.0.0.1", Port: port, Encryption: "none", FromEmail: "sender@example.com"}); err != nil {
				t.Fatal(err)
			}
			output := captureSMTPLogs(t)
			sendErr := svc.SendRegistrationEmailCode(EmailCodeRequest{Email: recipient})
			message := finish()
			var entry model.EmailLog
			if err := db.Where("recipient = ?", recipient).First(&entry).Error; err != nil {
				t.Fatal(err)
			}
			if !tc.accepted {
				var stage *smtpStageError
				if !errors.As(sendErr, &stage) || stage.stage != "finish_data" || entry.Status != emailLogStatusFailed || entry.Stage != stage.stage || !strings.Contains(entry.Reason, "554 message rejected") {
					t.Fatalf("lost DATA rejection: %v, status %q, stage %q", sendErr, entry.Status, entry.Stage)
				}
				var count int64
				if err := db.Model(&model.EmailVerificationCode{}).Where("email = ?", recipient).Count(&count).Error; err != nil || count != 0 {
					t.Fatalf("rejected message left %d codes: %v", count, err)
				}
				return
			}
			if sendErr != nil || entry.Status != emailLogStatusSent || entry.Stage != "" || entry.Reason != "" {
				t.Fatalf("accepted message marked failed: %v, status %q, stage %q", sendErr, entry.Status, entry.Stage)
			}
			if !strings.Contains(output.String(), "smtp quit failed") || strings.Contains(output.String(), recipient) {
				t.Fatal("expected a redacted QUIT warning")
			}
			mailItem, err := mail.ReadMessage(bytes.NewReader(message))
			if err != nil {
				t.Fatal(err)
			}
			subject, err := new(mime.WordDecoder).DecodeHeader(mailItem.Header.Get("Subject"))
			if err != nil {
				t.Fatal(err)
			}
			code, _, _ := strings.Cut(subject, " ")
			if _, err := svc.VerifyRegistrationEmailCode(recipient, code); err != nil {
				t.Fatalf("accepted code no longer usable: %v", err)
			}
		})
	}
}

func TestSMTPDeliveryLogsProtocolFailureStage(t *testing.T) {
	for _, test := range []struct {
		name, encryption, username, stage, detail string
		exchanges                                 []smtpExchange
	}{
		{name: "greeting", stage: "greeting", detail: "554 SMTP service unavailable", exchanges: []smtpExchange{{"", "554 SMTP service unavailable\r\n"}}},
		{name: "starttls", encryption: "starttls", stage: "starttls", detail: "454 TLS temporarily unavailable", exchanges: []smtpExchange{
			{"", "220 localhost\r\n"}, {"EHLO ", "250-localhost\r\n250 STARTTLS\r\n"}, {"STARTTLS", "454 TLS temporarily unavailable\r\n"},
		}},
		{name: "auth", username: "smtp-user", stage: "auth", detail: "535 5.7.8 Authentication credentials invalid", exchanges: []smtpExchange{
			{"", "220 localhost\r\n"}, {"EHLO ", "250-localhost\r\n250 AUTH PLAIN\r\n"}, {"AUTH PLAIN ", "535 5.7.8 Authentication credentials invalid\r\n"},
		}},
		{name: "recipient", stage: "rcpt_to", detail: "550 5.1.1 Recipient rejected", exchanges: []smtpExchange{
			{"", "220 localhost\r\n"}, {"EHLO ", "250 localhost\r\n"}, {"MAIL FROM:", "250 OK\r\n"}, {"RCPT TO:", "550 5.1.1 Recipient rejected\r\n"},
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			output := captureSMTPLogs(t)
			port, finish := startSMTPTestServer(t, test.exchanges)
			setting := EmailSettingValue{Host: "127.0.0.1", Port: port, Encryption: test.encryption, Username: test.username, Password: "smtp-secret", FromEmail: "sender@example.com"}
			err := New(nil, nil, nil).deliverEmail(setting, EmailDelivery{Recipient: "reader@example.com", Mail: OutgoingMail{Subject: "Verification", Text: "Your code is 123456."}})
			finish()
			var reply *textproto.Error
			if err == nil || !strings.HasPrefix(err.Error(), "smtp "+test.stage+": ") || !errors.As(err, &reply) || fmt.Sprintf("%d %s", reply.Code, reply.Msg) != test.detail {
				t.Fatalf("expected SMTP stage and reply, got %v", err)
			}
			var entry struct{ Error string }
			if jsonErr := json.Unmarshal(output.Bytes(), &entry); jsonErr != nil || entry.Error != err.Error() {
				t.Fatalf("missing detailed failure log: %s", output.String())
			}
		})
	}
}

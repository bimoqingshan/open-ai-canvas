package auth

import (
	"context"
	"strings"
	"testing"
	"time"

	"yingce/backend/internal/model"
)

type verificationSignupHost struct {
	*signupBonusSpyHost
	block               bool
	rateKeys, referrals []string
}

func (h *verificationSignupHost) AllowRequest(_ context.Context, key string, _ int, _ time.Duration) (bool, error) {
	h.rateKeys = append(h.rateKeys, key)
	return !h.block, nil
}

func (h *verificationSignupHost) BindReferral(userID, code string) {
	h.referrals = append(h.referrals, userID+":"+code)
}

func TestVerificationLoginSignup(t *testing.T) {
	for _, tc := range []struct {
		name, method, step string
	}{
		{"phone", "sms", ""},
		{"email", "email", ""},
		{"phone_then_email", "sms", "email"},
		{"email_then_phone", "email", "sms"},
		{"required_address", "sms", "email_address"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, db, admin, _ := newProfileTestService(t)
			host := &verificationSignupHost{signupBonusSpyHost: &signupBonusSpyHost{Host: s.host}}
			s.host = host
			sms := &captureResetSMS{deliver: make(chan struct{}, 1)}
			mail := &captureResetSMS{deliver: make(chan struct{}, 1)}
			s.SetSMSDelivery(sms)
			s.SetMailSender(func(_ EmailSettingValue, _, _, body string) error {
				mail.code = codeFromEmailBody(body)
				mail.deliver <- struct{}{}
				return nil
			})
			if tc.step == "email_address" {
				seedRegistrationSetting(t, db, `{"enabled":true,"emailRequired":true}`)
			} else {
				seedRegistrationSetting(t, db, `{"enabled":true}`)
			}
			dual := tc.step == "sms" || tc.step == "email"
			policy := VerificationPolicy{SMSLogin: true, EmailLogin: true, SMSRegistration: !dual, EmailRegistration: !dual, SMSAndEmailRegistration: dual}
			if _, err := s.UpdateVerificationPolicy(admin, policy); err != nil {
				t.Fatal(err)
			}
			const email, phone = "new@example.com", "+8613900001234"
			send := func(method, pending string) VerificationConfirm {
				t.Helper()
				req := VerificationRequest{Purpose: "login", Method: method, AutoRegister: true}
				if pending != "" {
					req.Purpose, req.RegistrationTicket = registrationExtra, pending
				}
				if method == "sms" {
					req.Phone = phone
					sms.code = ""
				} else {
					req.Email = email
					mail.code = ""
				}
				ticket, err := s.StartVerification(t.Context(), nil, req)
				if err != nil || ticket.LoginOnly {
					t.Fatalf("start %s: %v", method, err)
				}
				if pending == "" {
					ready := sms.deliver
					if method == "email" {
						ready = mail.deliver
					}
					select {
					case <-ready:
					case <-time.After(time.Second):
						t.Fatal("verification delivery did not complete")
					}
				}
				confirm := VerificationConfirm{Ticket: ticket.Ticket, RegistrationTicket: pending, AcceptedTerms: true}
				if method == "sms" {
					confirm.SMSCode = sms.code
				} else {
					confirm.EmailCode = mail.code
				}
				if len(confirm.SMSCode+confirm.EmailCode) != 6 {
					t.Fatalf("no %s code delivered", method)
				}
				return confirm
			}
			before, err := s.repo.UserCount()
			if err != nil {
				t.Fatal(err)
			}
			confirm := send(tc.method, "")
			withoutTerms := confirm
			withoutTerms.AcceptedTerms = false
			if _, err := s.LoginVerification(withoutTerms); err == nil || !strings.Contains(err.Error(), "请先同意") {
				t.Fatalf("signup without terms: %v", err)
			}
			wrong := confirm
			wrong.SMSCode, wrong.EmailCode = "wrong", "wrong"
			if _, err := s.LoginVerification(wrong); err == nil {
				t.Fatal("incorrect code accepted")
			}
			if tc.step != "" {
				next, err := s.LoginVerification(confirm)
				if err != nil || next.RegistrationStep != tc.step || next.RegistrationTicket == "" || next.AuthSessionResult != nil {
					t.Fatalf("expected %s without a session: %v", tc.step, err)
				}
				if _, err := s.LoginVerification(confirm); err == nil {
					t.Fatal("first ticket still usable")
				}
				if dual {
					confirm = send(tc.step, next.RegistrationTicket)
				} else {
					confirm = VerificationConfirm{RegistrationTicket: next.RegistrationTicket, AcceptedTerms: true, Email: email}
				}
			}
			if n, err := s.repo.UserCount(); err != nil || n != before || len(host.userIDs) != 0 {
				t.Fatalf("unexpected signup before confirmation: count=%d err=%v", n, err)
			}
			confirm.RegisterPerHour = 1
			confirm.LoginContext.IP = "192.0.2.1"
			confirm.Context = t.Context()
			confirm.ReferralCode = "ABCD1234"
			host.block = true
			if _, err := s.LoginVerification(confirm); err == nil || !strings.Contains(err.Error(), "注册次数") {
				t.Fatalf("registration rate limit was not enforced: %v", err)
			}
			if len(host.rateKeys) != 1 || host.rateKeys[0] != "register:192.0.2.1" || len(host.userIDs) != 0 || len(host.referrals) != 0 {
				t.Fatal("signup limit or side effects do not match password registration")
			}
			host.block = false
			result, err := s.LoginVerification(confirm)
			if err != nil || !result.Registered || result.Session == "" {
				t.Fatalf("expected signup and login: %v", err)
			}
			u, err := s.repo.User(result.User.ID)
			if err != nil || u.Role != model.UserRoleUser || u.PasswordHash != "" || strings.Contains(u.Username, phone) || strings.Contains(u.Username, email) {
				t.Fatalf("invalid passwordless account: %v", err)
			}
			if (u.EmailVerifiedAt != nil) != (tc.method == "email" || dual) || (u.PhoneVerifiedAt != nil) != (tc.method == "sms" || dual) || (tc.step == "email_address" && u.Email != email) {
				t.Fatal("incorrect verification status")
			}
			if _, err := s.LoginVerification(confirm); err == nil {
				t.Fatal("signup ticket reused")
			}
			if err := db.Where("1 = 1").Delete(&model.NotificationQuota{}).Error; err != nil {
				t.Fatal(err)
			}
			existing := send(tc.method, "")
			existing.AcceptedTerms = false
			existing.ReferralCode = "OTHER"
			existing.RegisterPerHour = 1
			host.block = true
			if _, err := s.LoginVerification(existing); err == nil || !strings.Contains(err.Error(), "请先同意") {
				t.Fatalf("existing account login without terms: %v", err)
			}
			existing.AcceptedTerms = true
			login, err := s.LoginVerification(existing)
			if err != nil || login.Registered || login.User.ID != u.ID || len(host.userIDs) != 1 || host.userIDs[0] != u.ID {
				t.Fatalf("expected same user and exactly one bonus: %v", err)
			}
			if len(host.referrals) != 1 || host.referrals[0] != u.ID+":ABCD1234" {
				t.Fatal("referral should only bind once on registration")
			}
			if err := s.ChangeProfilePassword(u, login.Session, ProfilePasswordRequest{NewPassword: "first-password"}); err != nil {
				t.Fatalf("initial password setup: %v", err)
			}
		})
	}
}

func TestVerificationSignupCannotBootstrapAdmin(t *testing.T) {
	s, db := newRegistrationTestService(t)
	s.host = profileTestHost{}
	if err := db.Create(&model.SystemSetting{Key: registrationSettingKey, ValueJSON: `{"enabled":true}`}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.SystemSetting{Key: authPolicyKey, ValueJSON: `{"emailLogin":true,"emailRegistration":true}`}).Error; err != nil {
		t.Fatal(err)
	}
	s.SetMailSender(func(EmailSettingValue, string, string, string) error {
		t.Fatal("sent a registration code for first user")
		return nil
	})
	ticket, err := s.StartVerification(t.Context(), nil, VerificationRequest{Purpose: "login", Method: "email", Email: "initial@example.com", AutoRegister: true})
	if err != nil || !ticket.LoginOnly {
		t.Fatalf("bootstrap signup allowed: %v", err)
	}
	id, _, _ := strings.Cut(ticket.Ticket, ".")
	if v, err := s.repo.AuthVerification(id); err != nil || v.Ready {
		t.Fatalf("bootstrap ticket should remain unusable: %v", err)
	}
}

func TestVerificationSignupExtraMustBelongToPrimary(t *testing.T) {
	s, db, admin, _ := newProfileTestService(t)
	seedRegistrationSetting(t, db, `{"enabled":true}`)
	sms := &captureResetSMS{deliver: make(chan struct{}, 1)}
	s.SetSMSDelivery(sms)
	if _, err := s.UpdateVerificationPolicy(admin, VerificationPolicy{SMSLogin: true, SMSAndEmailRegistration: true}); err != nil {
		t.Fatal(err)
	}
	pending := func(phone string) string {
		t.Helper()
		ticket, err := s.StartVerification(t.Context(), nil, VerificationRequest{Purpose: "login", Method: "sms", Phone: phone, AutoRegister: true})
		if err != nil {
			t.Fatal(err)
		}
		_ = awaitResetSMS(t, sms)
		result, err := s.LoginVerification(VerificationConfirm{Ticket: ticket.Ticket, SMSCode: sms.code, AcceptedTerms: true})
		if err != nil || result.RegistrationStep != "email" {
			t.Fatalf("expected pending email verification: %v", err)
		}
		return result.RegistrationTicket
	}
	first, second := pending("13900001234"), pending("13900001235")
	var code string
	delivered := make(chan struct{}, 1)
	s.SetMailSender(func(_ EmailSettingValue, _, _, body string) error {
		code = codeFromEmailBody(body)
		delivered <- struct{}{}
		return nil
	})
	extra, err := s.StartVerification(t.Context(), nil, VerificationRequest{Purpose: registrationExtra, Method: "email", Email: "second@example.com", RegistrationTicket: second})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-delivered:
	case <-time.After(time.Second):
		t.Fatal("email delivery did not complete")
	}
	req := VerificationConfirm{Ticket: extra.Ticket, EmailCode: code, AcceptedTerms: true, RegistrationTicket: first}
	if _, err := s.LoginVerification(req); err == nil {
		t.Fatal("extra ticket accepted for a different registration")
	}
	req.RegistrationTicket = second
	if result, err := s.LoginVerification(req); err != nil || !result.Registered {
		t.Fatalf("matching ticket rejected: %v", err)
	}
}

func TestVerificationLoginExcludesLinkedIdentityFromInitialPassword(t *testing.T) {
	for _, provider := range []string{"wechat", "linuxdo", oidcProvider} {
		t.Run(provider, func(t *testing.T) {
			s, db, user, _ := newProfileTestService(t)
			user.Role = model.UserRoleUser
			user.PasswordHash = ""
			if err := db.Save(user).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.repo.CreateUserIdentity(&model.UserIdentity{ID: "linked", UserID: user.ID, Provider: provider, Subject: "id"}); err != nil {
				t.Fatal(err)
			}
			result, err := s.createAuthSession(user, NewLoginLog("sms", "login", LoginContext{}))
			if err != nil {
				t.Fatal(err)
			}
			_, session, err := s.profileSession(user, result.Session)
			if err != nil || session.ReauthenticatedAt != nil {
				t.Fatalf("unexpected reauthentication for %s: %v", provider, err)
			}
		})
	}
}

func TestVerificationLoginSignupRestrictions(t *testing.T) {
	s, db, admin, _ := newProfileTestService(t)
	seedRegistrationSetting(t, db, `{"enabled":true}`)
	if _, err := s.UpdateVerificationPolicy(admin, VerificationPolicy{EmailLogin: true, EmailRegistration: true}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.User{ID: "disabled", Username: "disabled", Email: "disabled@example.com", Status: model.UserStatusDisabled}).Error; err != nil {
		t.Fatal(err)
	}
	checkInactive := func(email string, optIn, loginOnly bool) {
		t.Helper()
		ticket, err := s.StartVerification(t.Context(), nil, VerificationRequest{Purpose: "login", Method: "email", Email: email, AutoRegister: optIn})
		if err != nil || ticket == nil || ticket.LoginOnly != loginOnly {
			t.Fatalf("unexpected public response for %s: %v", email, err)
		}
		id, _, _ := strings.Cut(ticket.Ticket, ".")
		v, err := s.repo.AuthVerification(id)
		if err != nil || v.Ready || v.UserID != "" {
			t.Fatalf("expected unusable ticket for %s: %v", email, err)
		}
	}
	checkInactive(admin.Email, true, false) // 已占用但未经验证
	checkInactive("disabled@example.com", true, false)
	checkInactive("legacy@example.com", false, false)
	checkInactive("outside@external.example", true, true)
	if err := db.Model(&model.SystemSetting{}).Where("key = ?", registrationSettingKey).Update("value_json", `{"enabled":false}`).Error; err != nil {
		t.Fatal(err)
	}
	checkInactive("closed@example.com", true, true)
}

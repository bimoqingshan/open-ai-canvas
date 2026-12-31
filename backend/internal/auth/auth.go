package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/mail"
	"regexp"
	"strings"
	"time"
	"yingce/backend/internal/kernel"
	"yingce/backend/internal/repository"

	"yingce/backend/internal/model"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

const SessionCookieName = "open_ai_canvas_session"

const sessionMaxAge = 30 * 24 * time.Hour

var usernamePattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{3,32}$`)

var usernameInvalidChars = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

// AuthError 保留为兼容别名；跨认证域的新代码应直接使用 AppError。
type AuthError = kernel.AppError

type RegisterRequest struct {
	CaptchaProof
	wechatRegistration *model.OAuthState
	Context            context.Context `json:"-"`
	LoginContext       LoginContext    `json:"-"`
	Username           string          `json:"username"`
	Email              string          `json:"email"`
	EmailCode          string          `json:"emailCode"`
	Phone              string          `json:"phone"`
	SMSCode            string          `json:"smsCode"`
	Ticket             string          `json:"ticket"`
	DisplayName        string          `json:"displayName"`
	Password           string          `json:"password"`
	AcceptedTerms      bool            `json:"acceptedTerms"`
	ReferralCode       string          `json:"referralCode"`
}

type LoginRequest struct {
	CaptchaProof
	Context      context.Context `json:"-"`
	LoginContext LoginContext    `json:"-"`
	Username     string          `json:"username"`
	Password     string          `json:"password"`
	// AutoRegister 由登录注册一体表单提交：账号不存在且允许注册时返回 account_not_registered，
	// 客户端据此在同一表单补齐注册信息，不再提示“密码不正确”。
	AutoRegister bool `json:"autoRegister"`
}

type PublicAuthSettings struct {
	VerificationPolicy
	SMSBindingAvailable   bool `json:"smsBindingAvailable"`
	EmailBindingAvailable bool `json:"emailBindingAvailable"`
	FirstUser             bool `json:"firstUser"`
	RegistrationEnabled   bool `json:"registrationEnabled"`
	LinuxDOEnabled        bool `json:"linuxdoEnabled"`
	WechatEnabled         bool `json:"wechatEnabled"`
	OIDCEnabled           bool `json:"oidcEnabled"`
	EmailEnabled          bool `json:"emailEnabled"`
	EmailCodeRequired     bool `json:"emailCodeRequired"`
	// EmailRequired：注册必须填写邮箱；EmailVerificationRequired：注册必须先通过验证码。
	EmailRequired             bool   `json:"emailRequired"`
	EmailVerificationRequired bool   `json:"emailVerificationRequired"`
	AgreementTitle            string `json:"agreementTitle,omitempty"`
	AgreementContent          string `json:"agreementContent,omitempty"`
	// LoginMode 决定前台登录入口：modal 弹窗，page 跳转独立页面。
	LoginMode string              `json:"loginMode"`
	Captcha   PublicCaptchaConfig `json:"captcha"`
}

type AuthSessionResult struct {
	User       AuthUser `json:"user"`
	Session    string   `json:"session"`
	MaxAgeSecs int      `json:"maxAgeSecs"`
}

type AuthUser struct {
	model.User
	AvatarURL        string `json:"avatarUrl,omitempty"`
	IdentityProvider string `json:"identityProvider,omitempty"`
	IdentityID       string `json:"identityId,omitempty"`
	IdentityUsername string `json:"identityUsername,omitempty"`
}

func (s *Service) PublicAuthSettings() (*PublicAuthSettings, error) {
	count, err := s.repo.UserCount()
	if err != nil {
		return nil, err
	}
	captcha, err := s.publicCaptchaConfig()
	if err != nil {
		return nil, err
	}
	if count == 0 {
		// 首个管理员同样要看到服务协议，不能因为跳过注册校验就丢失协议字段。
		agreementTitle, agreementContent := s.RegistrationAgreement()
		// 与协议字段一致：首个账号创建前配置读取失败只影响展示，打开方式保持默认弹窗。
		loginMode := LoginModeModal
		if _, registration, err := s.readRegistrationSetting(); err == nil {
			loginMode = normalizeLoginMode(registration.LoginMode)
		}
		return &PublicAuthSettings{FirstUser: true, RegistrationEnabled: true, LinuxDOEnabled: false, AgreementTitle: agreementTitle, AgreementContent: agreementContent, LoginMode: loginMode, Captcha: captcha}, nil
	}
	_, registration, err := s.readRegistrationSetting()
	if err != nil {
		return nil, err
	}
	emailEnabled, err := s.EmailEnabled()
	if err != nil {
		return nil, err
	}
	p, err := s.verificationPolicy()
	if err != nil {
		return nil, err
	}
	smsLogin, err := s.smsAvailable("login")
	if err != nil {
		return nil, err
	}
	smsRegister, err := s.smsAvailable("register")
	if err != nil {
		return nil, err
	}
	smsBind, err := s.smsAvailable("bind")
	if err != nil {
		return nil, err
	}
	requireRegistrationCode := registration.verificationRequired() || p.SMSAndEmailRegistration
	p.SMSLogin = p.SMSLogin && smsLogin
	if p.SMSPasswordReset {
		p.SMSPasswordReset, err = s.smsAvailable(passwordResetPurpose)
		if err != nil {
			return nil, err
		}
	}
	p.EmailLogin = p.EmailLogin && emailEnabled
	p.SMSRegistration = p.SMSRegistration && smsRegister
	p.EmailRegistration = p.EmailRegistration && emailEnabled
	p.SMSAndEmailRegistration = p.SMSAndEmailRegistration && smsRegister && emailEnabled
	agreementTitle, agreementContent := s.RegistrationAgreement()
	return &PublicAuthSettings{
		VerificationPolicy:        p,
		SMSBindingAvailable:       smsBind,
		EmailBindingAvailable:     emailEnabled,
		FirstUser:                 false,
		RegistrationEnabled:       registration.Enabled,
		LinuxDOEnabled:            s.LinuxDOEnabled(),
		WechatEnabled:             s.WechatEnabled(),
		OIDCEnabled:               readOIDCConfig().enabled(),
		EmailEnabled:              emailEnabled,
		EmailCodeRequired:         requireRegistrationCode && (p.EmailRegistration || p.SMSAndEmailRegistration),
		EmailRequired:             registration.emailRequired(),
		EmailVerificationRequired: requireRegistrationCode,
		AgreementTitle:            agreementTitle,
		AgreementContent:          agreementContent,
		LoginMode:                 normalizeLoginMode(registration.LoginMode),
		Captcha:                   captcha,
	}, nil
}

func (s *Service) requireAcceptedAgreement(accepted bool) error {
	if !accepted {
		return kernel.BadAuthRequest("请先同意" + s.AgreementTitleForMessage())
	}
	return nil
}

func (s *Service) Register(req RegisterRequest) (*AuthSessionResult, error) {
	if err := s.VerifyCaptcha(req.Context, req.CaptchaProof, req.LoginContext.IP); err != nil {
		return nil, err
	}
	if err := s.requireAcceptedAgreement(req.AcceptedTerms); err != nil {
		return nil, err
	}
	username := NormalizeUsername(req.Username)
	email := NormalizeEmail(req.Email)
	// 一体表单用邮箱作账号时不提交用户名，加锁后再按邮箱前缀生成。
	generateUsername := username == "" && email != ""
	if !generateUsername {
		if err := ValidateUsername(username); err != nil {
			return nil, err
		}
	}
	if req.wechatRegistration == nil || req.Password != "" {
		if err := ValidatePassword(req.Password); err != nil {
			return nil, err
		}
	}
	if email != "" {
		if err := ValidateEmail(email); err != nil {
			return nil, err
		}
	}
	// 在获取全局 registrationMu 之前完成高耗时 bcrypt 哈希，避免并发注册在锁内串行阻塞 CPU。
	passwordHash := ""
	if req.Password != "" {
		var err error
		passwordHash, err = HashPassword(req.Password)
		if err != nil {
			return nil, err
		}
	}
	s.registrationMu.Lock()
	regLocked := true
	unlockReg := func() {
		if regLocked {
			regLocked = false
			s.registrationMu.Unlock()
		}
	}
	defer unlockReg()
	count, err := s.repo.UserCount()
	if err != nil {
		return nil, err
	}
	if count > 0 {
		// Once bootstrapped, DB unique indexes and lockRegistrationEmail guard concurrent registrations.
		unlockReg()
	}
	var verifiedCode *model.EmailVerificationCode
	var verification *model.AuthVerification
	phone := ""
	if count > 0 {
		_, registration, err := s.readRegistrationSetting()
		if err != nil {
			return nil, err
		}
		if !registration.Enabled {
			return nil, kernel.Forbidden("管理员未开放新用户注册")
		}
		if registration.emailRequired() && email == "" {
			return nil, kernel.BadAuthRequest("请输入邮箱")
		}
		if email != "" {
			if err := s.validateRegistrationEmailDomain(email); err != nil {
				return nil, err
			}
		}
		if req.Ticket != "" {
			verification, err = s.verifyTicket("register", VerificationConfirm{Ticket: req.Ticket, EmailCode: req.EmailCode, SMSCode: req.SMSCode})
			if err != nil {
				return nil, err
			}
			// 短信验证时邮箱可以另填，按未验证保存；邮箱验证时提交的邮箱必须与验证码一致。
			if (verification.Email != "" && verification.Email != email) || (verification.Email == "" && verification.Method != "sms") || (verification.Phone != "" && strings.TrimSpace(req.Phone) != verification.Phone && "+86"+strings.TrimSpace(req.Phone) != verification.Phone) || (verification.Phone == "" && req.Phone != "") {
				return nil, invalidVerification()
			}
			phone = verification.Phone
			if err := s.contactAvailable(email, phone, ""); err != nil {
				return nil, err
			}
		} else {
			p, err := s.verificationPolicy()
			if err != nil {
				return nil, err
			}
			if p.SMSAndEmailRegistration || req.Phone != "" {
				return nil, kernel.BadAuthRequest("请先获取本次注册验证码")
			}
			if registration.verificationRequired() {
				if !p.EmailRegistration {
					return nil, kernel.BadAuthRequest("请先获取本次注册验证码")
				}
				if email == "" {
					return nil, kernel.BadAuthRequest("请输入邮箱")
				}
				verifiedCode, err = s.VerifyRegistrationEmailCode(email, req.EmailCode)
				if err != nil {
					return nil, err
				}
			}
		}
	}
	if generateUsername {
		if username, err = s.usernameFromEmail(email); err != nil {
			return nil, err
		}
	}
	req.Username, req.Email, req.Phone = username, email, phone
	user, err := s.createRegistration(req, passwordHash, verification, verifiedCode, count == 0, "")
	if err != nil {
		return nil, err
	}
	method := "password"
	if req.wechatRegistration != nil {
		method = "wechat"
	}
	event := NewLoginLog(method, "registration", req.LoginContext)
	result, err := s.createAuthSession(user, event)
	if err != nil {
		return nil, s.recordLoginFailure(event, err)
	}
	return result, nil
}

// 口令注册与验证码建号共用凭证消费、用户创建和注册赠送事务。联系方式由调用方校验并定型。
func (s *Service) createRegistration(req RegisterRequest, passwordHash string, verification *model.AuthVerification, verifiedCode *model.EmailVerificationCode, firstUser bool, extraVerificationID string) (*model.User, error) {
	if _, err := s.repo.UserByUsername(req.Username); err == nil {
		return nil, kernel.BadAuthRequest("用户名已存在")
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	if req.Email != "" {
		if err := s.repo.CheckEmailAvailable(req.Email, ""); err != nil {
			return nil, err
		}
	}
	now := time.Now()
	user := model.User{
		ID:           kernel.NewID(),
		Username:     req.Username,
		Email:        req.Email,
		Phone:        req.Phone,
		DisplayName:  NormalizeDisplayName(req.DisplayName, req.Username),
		Role:         model.UserRoleUser,
		Status:       model.UserStatusActive,
		PasswordHash: passwordHash,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if firstUser {
		if req.wechatRegistration != nil {
			return nil, kernel.Forbidden("请先创建本地管理员账号")
		}
		user.Role = model.UserRoleAdmin
	}
	createUser := func(repo *repository.Repository) error {
		if verification != nil {
			if extraVerificationID != "" {
				if err := repo.ConsumeRegistrationExtra(extraVerificationID, now); err != nil {
					if errors.Is(err, repository.ErrVerificationInvalid) {
						return invalidVerification()
					}
					return err
				}
			}
			if verification.Email != "" {
				user.EmailVerifiedAt = &now
			}
			if user.Phone != "" {
				user.PhoneVerifiedAt = &now
			}
			if err := repo.CreateUserWithVerification(&user, verification.ID); err != nil {
				if errors.Is(err, repository.ErrVerificationInvalid) {
					return invalidVerification()
				}
				return err
			}
			return nil
		}
		if verifiedCode != nil {
			user.EmailVerifiedAt = &now
			return repo.CreateUserWithEmailVerification(&user, verifiedCode.ID, time.Now())
		}
		return repo.CreateRegisteredUser(&user)
	}
	err := s.repo.Transaction(func(repo *repository.Repository) error {
		var identity *model.UserIdentity
		if pending := req.wechatRegistration; pending != nil {
			state, err := repo.ConsumeOAuthState(wechatRegistrationProvider, pending.StateHash)
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return kernel.BadAuthRequest("微信注册已过期或已完成，请重新登录")
			}
			if err != nil {
				return err
			}
			var profile wechatProfile
			if state.ID != pending.ID || json.Unmarshal([]byte(state.ProfileJSON), &profile) != nil || profile.Subject == "" {
				return kernel.BadAuthRequest("微信注册身份无效")
			}
			identity = &model.UserIdentity{ID: kernel.NewID(), UserID: user.ID, Provider: "wechat", Subject: profile.Subject, ProviderUsername: profile.Name, AvatarURL: profile.AvatarURL}
		}
		if err := createUser(repo); err != nil {
			return err
		}
		if identity != nil {
			if err := repo.CreateUserIdentity(identity); err != nil {
				return err
			}
		}
		return s.host.EnsureSignupBonus(repo, user.ID)
	})
	if err != nil {
		return nil, err
	}
	if !firstUser {
		s.host.BindReferral(user.ID, req.ReferralCode)
	}
	return &user, nil
}

// LoginRateLimitSubject uses the same account lookup as password authentication.
func (s *Service) LoginRateLimitSubject(account string) (string, error) {
	account = strings.TrimSpace(account)
	user, err := s.repo.UserByAccount(account)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "input:" + strings.ToLower(account), nil
	}
	if err != nil {
		return "", err
	}
	return "user:" + user.ID, nil
}

func (s *Service) Login(req LoginRequest) (result *AuthSessionResult, err error) {
	event := NewLoginLog("password", "login", req.LoginContext)
	event.Account = MaskLoginAccount(req.Username)
	defer func() {
		if err != nil {
			err = s.recordLoginFailure(event, err)
		}
	}()
	if err := s.VerifyCaptcha(req.Context, req.CaptchaProof, req.LoginContext.IP); err != nil {
		return nil, err
	}
	account := strings.TrimSpace(req.Username)
	user, err := s.repo.UserByAccount(account)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			if req.AutoRegister {
				if err := s.accountNotRegistered(account); err != nil {
					return nil, err
				}
			}
			return nil, kernel.Unauthorized("用户名、邮箱或密码不正确")
		}
		return nil, err
	}
	loginLogUser(event, user)
	if !verifyPassword(req.Password, user.PasswordHash) {
		return nil, kernel.Unauthorized("用户名、邮箱或密码不正确")
	}
	if user.Status != model.UserStatusActive {
		return nil, kernel.Forbidden("该账号已被禁用")
	}
	now := time.Now()
	user.LastLoginAt = &now
	user.UpdatedAt = now
	if err := s.repo.UpdateUserLoginTime(user.ID, now); err != nil {
		return nil, err
	}
	return s.createAuthSession(user, event)
}

// accountNotRegistered 只在允许创建账号且输入可以作为用户名或邮箱注册时返回 account_not_registered；
// 注册关闭时保持原来的“用户名、邮箱或密码不正确”，不额外暴露账号是否存在。
func (s *Service) accountNotRegistered(account string) error {
	count, err := s.repo.UserCount()
	if err != nil {
		return err
	}
	if count > 0 {
		enabled, err := s.RegistrationEnabled()
		if err != nil {
			return err
		}
		if !enabled {
			return nil
		}
	}
	kind := "username"
	if strings.Contains(account, "@") {
		if ValidateEmail(NormalizeEmail(account)) != nil {
			return nil
		}
		kind = "email"
	} else if ValidateUsername(account) != nil {
		return nil
	}
	return &kernel.AppError{Status: 404, Code: kernel.CodeAccountNotRegistered, Reason: kernel.ReasonAccountNotRegistered, Message: "该账号尚未注册，确认密码后即可创建账号", Details: map[string]any{"accountKind": kind}}
}

// usernameFromEmail 用邮箱前缀生成可用用户名；邮箱一体注册时用户不再单独填写用户名。
func (s *Service) usernameFromEmail(email string) (string, error) {
	local, _, _ := strings.Cut(email, "@")
	base := strings.Trim(usernameInvalidChars.ReplaceAllString(local, "-"), "-_")
	if len(base) > 24 {
		base = base[:24]
	}
	for len(base) < 3 {
		base += "0"
	}
	candidate := base
	for attempt := 0; attempt < 20; attempt++ {
		if attempt > 0 {
			candidate = base + "-" + RandomToken()[:6]
		}
		if _, err := s.repo.UserByUsername(candidate); errors.Is(err, gorm.ErrRecordNotFound) {
			return candidate, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", kernel.NewAppError(409, "无法生成可用的用户名，请改用用户名注册")
}

func (s *Service) Logout(cookieValue string, contexts ...LoginContext) error {
	return s.LogoutForExpectedUser(cookieValue, "", contexts...)
}

func (s *Service) LogoutForExpectedUser(cookieValue, expectedUserID string, contexts ...LoginContext) (err error) {
	sessionID, token := parseSessionCookie(cookieValue)
	if sessionID == "" || token == "" {
		return nil
	}
	var context LoginContext
	if len(contexts) > 0 {
		context = contexts[0]
	}
	event := NewLoginLog("unknown", "logout", context)
	event.Event = "logout"
	event.SessionRef = HashToken(sessionID)
	defer func() {
		if err != nil {
			err = s.recordLoginFailure(event, err)
		}
	}()
	err = s.repo.RevokeAuthSessionWithLog(sessionID, HashToken(token), event, expectedUserID)
	if errors.Is(err, repository.ErrAuthSessionUserMismatch) {
		return kernel.Forbidden("账号已切换，请重新加载后重试")
	}
	return err
}

func (s *Service) CurrentUser(cookieValue string) (*model.User, error) {
	sessionID, token := parseSessionCookie(cookieValue)
	if sessionID == "" || token == "" {
		return nil, kernel.Unauthorized("请先登录")
	}
	session, err := s.repo.AuthSession(sessionID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, kernel.Unauthorized("登录状态已失效")
		}
		return nil, err
	}
	if !hmac.Equal([]byte(session.TokenHash), []byte(HashToken(token))) {
		return nil, kernel.Unauthorized("登录状态已失效")
	}
	if time.Now().After(session.ExpiresAt) {
		if cleanupErr := s.repo.DeleteAuthSession(sessionID); cleanupErr != nil {
			log.Printf("expired auth session cleanup failed: session_id=%s error=%v", sessionID, cleanupErr)
		}
		return nil, kernel.Unauthorized("登录状态已失效")
	}
	user, err := s.repo.User(session.UserID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, kernel.Unauthorized("登录状态已失效")
	}
	if err != nil {
		return nil, err
	}
	if user.Status != model.UserStatusActive {
		return nil, kernel.Forbidden("该账号已被禁用")
	}
	return user, nil
}

// 认证响应只补充当前用户自己的第三方公开身份，不把身份表或密钥字段暴露给其他列表接口。
func (s *Service) PublicAuthUser(user *model.User) (AuthUser, error) {
	result := AuthUser{User: *user}
	if user.AvatarMode == "custom" {
		result.AvatarURL = profileAvatarURL(user)
	}
	identity, err := s.repo.UserIdentityForUser(user.ID, "linuxdo")
	if errors.Is(err, gorm.ErrRecordNotFound) {
		identity, err = s.repo.UserIdentityForUser(user.ID, "wechat")
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return result, nil
		}
	}
	if err != nil {
		return AuthUser{}, err
	}
	if user.AvatarMode == "" {
		result.AvatarURL = identity.AvatarURL
	}
	result.IdentityProvider = identity.Provider
	result.IdentityID = identity.Subject
	result.IdentityUsername = identity.ProviderUsername
	return result, nil
}

func (s *Service) createAuthSession(user *model.User, event *model.LoginLog) (*AuthSessionResult, error) {
	loginLogUser(event, user)
	publicUser, err := s.PublicAuthUser(user)
	if err != nil {
		return nil, err
	}
	token := RandomToken()
	now := time.Now()
	session := model.AuthSession{
		ID:        kernel.NewID(),
		UserID:    user.ID,
		TokenHash: HashToken(token),
		ExpiresAt: now.Add(sessionMaxAge),
		CreatedAt: now,
		UpdatedAt: now,
	}
	// 纯验证码账号首设密码可复用本会话的验证。PublicAuthUser 未展示 OIDC 身份，需另行排除。
	if user.Role == model.UserRoleUser && user.PasswordHash == "" && publicUser.IdentityProvider == "" && (event.Method == "sms" || event.Method == "email") {
		if _, err := s.repo.UserIdentityForUser(user.ID, oidcProvider); errors.Is(err, gorm.ErrRecordNotFound) {
			session.ReauthenticatedAt = &now
		} else if err != nil {
			return nil, err
		}
	}
	event.SessionRef = HashToken(session.ID)
	event.CreatedAt = now.UTC()
	if err := s.repo.CreateAuthSessionForUser(user, &session, event); err != nil {
		return nil, profileWriteError(err)
	}
	s.host.RecordActivity(user.ID, "login", 1)
	return &AuthSessionResult{User: publicUser, Session: session.ID + "." + token, MaxAgeSecs: int(sessionMaxAge.Seconds())}, nil
}

func HashPassword(password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	return string(hash), err
}

func verifyPassword(password string, hash string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func RandomToken() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return kernel.NewID() + kernel.NewID()
	}
	return hex.EncodeToString(b[:])
}

func parseSessionCookie(value string) (string, string) {
	parts := strings.SplitN(value, ".", 2)
	if len(parts) != 2 {
		return "", ""
	}
	return strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
}

func NormalizeUsername(value string) string {
	return strings.TrimSpace(value)
}

func NormalizeEmail(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

func NormalizeDisplayName(value string, fallback string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		value = fallback
	}
	runes := []rune(value)
	if len(runes) > 40 {
		value = string(runes[:40])
	}
	return value
}

func ValidateUsername(value string) error {
	if !usernamePattern.MatchString(value) {
		return kernel.BadAuthRequest("用户名需为 3-32 位字母、数字、下划线或连字符")
	}
	return nil
}

func ValidatePassword(value string) error {
	if len([]rune(value)) < 8 {
		return kernel.BadAuthRequest("密码至少 8 位")
	}
	if len([]byte(value)) > 72 {
		return kernel.BadAuthRequest("密码长度不能超过 72 字节")
	}
	return nil
}

func ValidateEmail(value string) error {
	addr, err := mail.ParseAddress(value)
	if err != nil || addr == nil || addr.Address != value {
		return kernel.BadAuthRequest("邮箱格式不正确")
	}
	return nil
}

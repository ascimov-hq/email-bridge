package connector

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/status"

	"github.com/ascimov-hq/email/pkg/emailid"
	"github.com/ascimov-hq/email/pkg/mailclient"
)

const (
	FlowIDIMAP  = "imap"
	FlowIDGmail = "gmail"

	StepIDCredentials = "com.intbox.email.login.credentials"
	StepIDServers     = "com.intbox.email.login.servers"
	StepIDComplete    = "com.intbox.email.login.complete"

	FieldEmail    = "email"
	FieldPassword = "password"
	FieldUsername = "username"
	FieldIMAPHost = "imap_host"
	FieldIMAPPort = "imap_port"
	FieldSMTPHost = "smtp_host"
	FieldSMTPPort = "smtp_port"
)

var (
	ErrLoginInvalidAddress = bridgev2.RespError{
		ErrCode:    "COM.INTBOX.EMAIL.INVALID_ADDRESS",
		Err:        "That doesn't look like a valid email address.",
		StatusCode: http.StatusBadRequest,
	}
	ErrLoginAuthFailed = bridgev2.RespError{
		ErrCode:    "COM.INTBOX.EMAIL.AUTH_FAILED",
		Err:        "The mail server rejected the email address or password. For Gmail, iCloud and Yahoo, use an app password.",
		StatusCode: http.StatusUnauthorized,
	}
	ErrLoginPasswordDisabled = bridgev2.RespError{
		ErrCode:    "COM.INTBOX.EMAIL.PASSWORD_LOGIN_DISABLED",
		Err:        "This mail server does not allow password login.",
		StatusCode: http.StatusForbidden,
	}
	ErrLoginServerUnreachable = bridgev2.RespError{
		ErrCode:    "COM.INTBOX.EMAIL.SERVER_UNREACHABLE",
		Err:        "Couldn't connect to the mail server. Check the server settings and try again.",
		StatusCode: http.StatusBadGateway,
	}
	ErrLoginAlreadyLinked = bridgev2.RespError{
		ErrCode:    "COM.INTBOX.EMAIL.ALREADY_LINKED",
		Err:        "This email address is already linked by another user.",
		StatusCode: http.StatusConflict,
	}
	ErrLoginInvalidPort = bridgev2.RespError{
		ErrCode:    "COM.INTBOX.EMAIL.INVALID_PORT",
		Err:        "Ports must be numbers between 1 and 65535.",
		StatusCode: http.StatusBadRequest,
	}
)

func (ec *EmailConnector) GetLoginFlows() []bridgev2.LoginFlow {
	return []bridgev2.LoginFlow{
		{Name: "Email (IMAP)", Description: "Log in with your email address and password", ID: FlowIDIMAP},
		{Name: "Gmail", Description: "Log in to Gmail with an app password", ID: FlowIDGmail},
	}
}

func (ec *EmailConnector) CreateLogin(ctx context.Context, user *bridgev2.User, flowID string) (bridgev2.LoginProcess, error) {
	switch flowID {
	case FlowIDIMAP, FlowIDGmail:
		return &PasswordLogin{main: ec, user: user, flow: flowID}, nil
	default:
		return nil, bridgev2.ErrInvalidLoginFlowID
	}
}

type PasswordLogin struct {
	main  *EmailConnector
	user  *bridgev2.User
	flow  string
	creds mailclient.Credentials
}

var _ bridgev2.LoginProcessUserInput = (*PasswordLogin)(nil)

func (pl *PasswordLogin) Cancel() {}

func (pl *PasswordLogin) Start(ctx context.Context) (*bridgev2.LoginStep, error) {
	passwordName := "Password"
	instructions := "Enter your email address and password. Gmail, iCloud and Yahoo need an app password."
	if pl.flow == FlowIDGmail {
		passwordName = "App password"
		instructions = "Enter your Gmail address and an app password from https://myaccount.google.com/apppasswords"
	}
	return &bridgev2.LoginStep{
		Type:         bridgev2.LoginStepTypeUserInput,
		StepID:       StepIDCredentials,
		Instructions: instructions,
		UserInputParams: &bridgev2.LoginUserInputParams{
			Fields: []bridgev2.LoginInputDataField{
				{Type: bridgev2.LoginInputFieldTypeEmail, ID: FieldEmail, Name: "Email address", Validate: validateAddress},
				{Type: bridgev2.LoginInputFieldTypePassword, ID: FieldPassword, Name: passwordName},
			},
		},
	}, nil
}

func validateAddress(input string) (string, error) {
	addr, err := emailid.NormalizeAddress(input)
	if err != nil {
		return "", ErrLoginInvalidAddress
	}
	return addr, nil
}

func validatePort(input string) (int, error) {
	port, err := strconv.Atoi(strings.TrimSpace(input))
	if err != nil || port < 1 || port > 65535 {
		return 0, ErrLoginInvalidPort
	}
	return port, nil
}

func (pl *PasswordLogin) SubmitUserInput(ctx context.Context, input map[string]string) (*bridgev2.LoginStep, error) {
	if _, ok := input[FieldIMAPHost]; ok {
		return pl.submitServers(ctx, input)
	}
	addr, err := validateAddress(input[FieldEmail])
	if err != nil {
		return nil, err
	}
	pl.creds = mailclient.Credentials{Address: addr, Username: addr, Password: input[FieldPassword]}
	prov, known := mailclient.DetectProvider(addr)
	if pl.flow == FlowIDGmail {
		prov, known = mailclient.Providers["gmail"], true
	}
	if !known {
		_, domain := emailid.SplitAddress(addr)
		return &bridgev2.LoginStep{
			Type:         bridgev2.LoginStepTypeUserInput,
			StepID:       StepIDServers,
			Instructions: "Enter your mail server settings.",
			UserInputParams: &bridgev2.LoginUserInputParams{
				Fields: []bridgev2.LoginInputDataField{
					{Type: bridgev2.LoginInputFieldTypeUsername, ID: FieldUsername, Name: "Username", DefaultValue: addr},
					{Type: bridgev2.LoginInputFieldTypeDomain, ID: FieldIMAPHost, Name: "IMAP server", DefaultValue: "imap." + domain},
					{Type: bridgev2.LoginInputFieldTypeUsername, ID: FieldIMAPPort, Name: "IMAP port", DefaultValue: "993", Pattern: `^\d{1,5}$`},
					{Type: bridgev2.LoginInputFieldTypeDomain, ID: FieldSMTPHost, Name: "SMTP server", DefaultValue: "smtp." + domain},
					{Type: bridgev2.LoginInputFieldTypeUsername, ID: FieldSMTPPort, Name: "SMTP port", DefaultValue: "465", Pattern: `^\d{1,5}$`},
				},
			},
		}, nil
	}
	pl.creds.Provider = prov.ID
	pl.creds.IMAPHost, pl.creds.IMAPPort = prov.IMAPHost, prov.IMAPPort
	pl.creds.SMTPHost, pl.creds.SMTPPort = prov.SMTPHost, prov.SMTPPort
	return pl.finish(ctx)
}

func (pl *PasswordLogin) submitServers(ctx context.Context, input map[string]string) (*bridgev2.LoginStep, error) {
	var err error
	if pl.creds.Address == "" {
		return nil, ErrLoginInvalidAddress
	}
	if u := strings.TrimSpace(input[FieldUsername]); u != "" {
		pl.creds.Username = u
	}
	pl.creds.IMAPHost = strings.TrimSpace(input[FieldIMAPHost])
	pl.creds.SMTPHost = strings.TrimSpace(input[FieldSMTPHost])
	if pl.creds.IMAPPort, err = validatePort(input[FieldIMAPPort]); err != nil {
		return nil, err
	}
	if pl.creds.SMTPPort, err = validatePort(input[FieldSMTPPort]); err != nil {
		return nil, err
	}
	return pl.finish(ctx)
}

func mapLoginError(err error) error {
	switch {
	case errors.Is(err, mailclient.ErrAuthFailed):
		return ErrLoginAuthFailed
	case errors.Is(err, mailclient.ErrLoginDisabled):
		return ErrLoginPasswordDisabled
	default:
		return ErrLoginServerUnreachable.WithMessage("Couldn't connect to the mail server: %v", err)
	}
}

func (pl *PasswordLogin) finish(ctx context.Context) (*bridgev2.LoginStep, error) {
	checkCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if err := mailclient.CheckIMAP(checkCtx, &pl.creds); err != nil {
		return nil, mapLoginError(err)
	}
	if err := mailclient.CheckSMTP(checkCtx, &pl.creds); err != nil {
		return nil, mapLoginError(err)
	}
	owner, existingID, err := pl.main.DB.AddressOwner(ctx, pl.creds.Address)
	if err != nil {
		return nil, fmt.Errorf("failed to check address owner: %w", err)
	}
	loginID := networkid.UserLoginID(emailid.StableLoginID(pl.creds.Address))
	if owner != "" {
		if owner != string(pl.user.MXID) {
			return nil, ErrLoginAlreadyLinked
		}
		loginID = existingID
	}
	ul, err := pl.user.NewLogin(ctx, &database.UserLogin{
		ID:         loginID,
		RemoteName: pl.creds.Address,
		RemoteProfile: status.RemoteProfile{
			Email: pl.creds.Address,
			Name:  pl.creds.Address,
		},
		Metadata: &UserLoginMetadata{Credentials: pl.creds},
	}, &bridgev2.NewLoginParams{DeleteOnConflict: true})
	if err != nil {
		return nil, fmt.Errorf("failed to save new login: %w", err)
	}
	ul.Client.Connect(ul.Log.WithContext(context.Background()))
	return &bridgev2.LoginStep{
		Type:           bridgev2.LoginStepTypeComplete,
		StepID:         StepIDComplete,
		Instructions:   fmt.Sprintf("Logged in as %s", pl.creds.Address),
		CompleteParams: &bridgev2.LoginCompleteParams{UserLoginID: ul.ID, UserLogin: ul},
	}, nil
}

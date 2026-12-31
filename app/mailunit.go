//go:build linux

package app

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/yongjohnlee80/autopanel/core/mail"
	"github.com/yongjohnlee80/autopanel/core/mail/provider"
	hostmail "github.com/yongjohnlee80/autopanel/host/mail"
	"github.com/yongjohnlee80/autopanel/host/webmail"
	"github.com/yongjohnlee80/autopanel/internal/hostcmd"
	"github.com/yongjohnlee80/autopanel/sdk/stalwart"
)

const (
	mailUnit             = "autopanel-mail.service"
	systemMailSocket     = "/run/autopanel-mail/mail.sock"
	systemMailAuthSocket = "/run/autopanel-mail-auth/auth.sock"
)

// MailSocket is where the mail page's process answers the gate, and
// MailAuthSocket where it asks the core.
func MailSocket() string     { return env("AUTOPANEL_MAIL_SOCKET", systemMailSocket) }
func MailAuthSocket() string { return env("AUTOPANEL_MAIL_AUTH_SOCKET", systemMailAuthSocket) }

// MailProcess is the mail page's process (autopanel --mail). Its unit confines
// it to the gate's socket, the core's, and the mail server on loopback.
func MailProcess(log *slog.Logger) error {
	sock := MailSocket()
	if err := os.Remove(sock); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	l, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	defer l.Close()
	// The socket takes its directory's group (setgid, the unit's), which is
	// the gate's: that group alone may connect.
	if err := os.Chmod(sock, 0o660); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	log.Info("autopanel mail answering", "socket", sock)
	return webmail.NewServer(webmail.NewClient(MailAuthSocket()), openMailbox, webmail.DefaultLimits(), log).Serve(ctx, l)
}

// openMailbox is the mailbox the core named, at the mail server's management
// port on loopback.
func openMailbox(a webmail.Answer) provider.Mailbox {
	return stalwart.Product{}.Mailbox("http://127.0.0.1:"+strconv.Itoa(mail.ManagePort), a.Account, a.Address, a.Secret)
}

// serveMailCore answers the mail page's process until ctx ends: as root, on a
// host that has its user. With no such user nothing listens.
func serveMailCore(ctx context.Context, core webmail.Core, log *slog.Logger) error {
	l, ok, err := listenForUser(ctx, MailAuthSocket(), hostmail.PageUser, func(err error) {
		log.Warn("webmail: a peer refused on the core's socket", "err", err)
	})
	if err != nil || !ok {
		return err
	}
	go func() {
		if err := webmail.ServeCore(l, core); err != nil && ctx.Err() == nil {
			log.Error("webmail: the core's socket stopped", "err", err)
		}
	}()
	return nil
}

// keepMailUnit is what runs the mail page's process while it is wanted, and
// stops it while it is not. It is nil for a core that is not root, or on a
// host that lacks the unit.
func keepMailUnit(wanted func(context.Context) (bool, error), log *slog.Logger) *keeper {
	if os.Getuid() != 0 {
		return nil
	}
	if _, err := os.Stat(filepath.Join("/etc/systemd/system", mailUnit)); err != nil {
		return nil
	}
	return newKeeper(wanted, func(ctx context.Context, on bool) error {
		verb := "stop"
		if on {
			verb = "start"
		}
		_, err := hostcmd.Run(ctx, hostcmd.Systemctl, "--no-block", verb, mailUnit)
		return err
	}, log)
}

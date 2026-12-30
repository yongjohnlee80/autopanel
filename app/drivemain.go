package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/yongjohnlee80/autopanel/core/drive/storage"
	hostdrive "github.com/yongjohnlee80/autopanel/host/drive"
	"github.com/yongjohnlee80/autopanel/sdk/s3"
)

// openBucket is the bucket the settings name, reached the one way they
// allow.
func openBucket(s hostdrive.Settings) (storage.Store, error) {
	reach, err := hostdrive.NewReach(s.Endpoint, s.Bucket, s.PathStyle)
	if err != nil {
		return nil, err
	}
	return s3.New(s3.Config{Endpoint: s.Endpoint, Region: s.Region, Bucket: s.Bucket, KeyID: s.KeyID, Secret: s.Secret, PathStyle: s.PathStyle, Transport: reach})
}

// driveCheckTime is how long a bucket may take over being tried.
const driveCheckTime = time.Minute

// driveCheck tries the bucket whose settings in gives: autopanel
// --drive-check, which the core runs as the drive's user. The settings carry
// the secret, so they come on standard input and never as an argument, and
// they lack the drive's key, which a try does not need.
func driveCheck(in io.Reader) error {
	var s hostdrive.Settings
	if err := json.NewDecoder(io.LimitReader(in, hostdrive.AskMessage)).Decode(&s); err != nil {
		return errors.New("drive: no settings on standard input")
	}
	b, err := openBucket(s)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), driveCheckTime)
	defer cancel()
	return hostdrive.Try(ctx, b)
}

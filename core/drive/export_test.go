package drive

import "time"

// SetNow gives the drive a clock, for a test.
func (d *Drive) SetNow(now func() time.Time) { d.now = now }

// Store is the store the drive is over, for a test that holds a drive itself.
func (d *Drive) Store() Store { return d.store }

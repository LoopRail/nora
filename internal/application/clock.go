package application

import "time"

// timeNow is the clock the application layer reads; tests may replace it.
var timeNow = time.Now

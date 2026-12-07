package floatguard

import (
	"math"
	"strconv"

	"github.com/Khr0x/rulefare/testfixtures/genericprobe"
)

var explicit float32
var inferred = math.Sqrt(2)
var parsed, _ = strconv.ParseFloat("1.5", 64)
var marker = genericprobe.RateMarker()
var minorUnits int64 = 125
var validMarker = genericprobe.IntMarker()

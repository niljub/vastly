package session

import (
	"fmt"
	"io"
	"math"

	"github.com/niljub/vastly/internal/picker"
	"github.com/niljub/vastly/internal/vast"
)

// modelTransfer estimates what the host charges to download the model files.
// An offer without a usable bandwidth price is unknown, never free.
func modelTransfer(o vast.Offer, modelBytes int64) string {
	rate := bandwidth(o)
	if math.IsNaN(rate) {
		return "model download cost unknown"
	}
	cost := picker.DownloadCost(rate, modelBytes)
	if math.IsNaN(cost) {
		return fmt.Sprintf("model download cost unknown at $%.3g/GB", rate)
	}
	if cost > 0 && cost < 0.01 {
		return fmt.Sprintf("model download <$0.01 at $%.3g/GB", rate)
	}
	return fmt.Sprintf("model download ~$%.2f at $%.3g/GB", cost, rate)
}

func printTransferNote(w io.Writer) {
	fmt.Fprintln(w, "note:      --max-price limits the hourly rate only. Model download is estimated from the file sizes.\n           The runtime image, uploads and repeated downloads are not included. Vast's bill is what counts.")
}

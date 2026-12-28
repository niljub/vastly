package session

import (
	"fmt"
	"io"
	"math"

	"github.com/niljub/vastly/internal/vast"
)

// modelTransfer estimates what the host charges to download the model files.
// An offer without a usable bandwidth price is unknown, never free.
func modelTransfer(o vast.Offer, modelBytes int64) string {
	if o.InetDownCost == nil {
		return "model download cost unknown"
	}
	rate := float64(*o.InetDownCost)
	if rate < 0 || math.IsNaN(rate) || math.IsInf(rate, 0) {
		return "model download cost unknown"
	}
	if modelBytes <= 0 {
		return fmt.Sprintf("model download cost unknown at $%.3g/GB", rate)
	}
	cost := rate * float64(modelBytes) / 1e9
	if cost > 0 && cost < 0.01 {
		return fmt.Sprintf("model download <$0.01 at $%.3g/GB", rate)
	}
	return fmt.Sprintf("model download ~$%.2f at $%.3g/GB", cost, rate)
}

func printTransferNote(w io.Writer) {
	fmt.Fprintln(w, "note:      --max-price limits the hourly rate only. Model download is estimated from the file sizes.\n           The runtime image, uploads and repeated downloads are not included. Vast's bill is what counts.")
}

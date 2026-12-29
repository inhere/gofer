package client

import (
	"net/http"
	"strconv"
)

// DeliveryStatus is the redacted, body-free status of one outbound notification
// delivery returned by GET /v1/notify/deliveries/{id}.
type DeliveryStatus struct {
	ID          int64  `json:"id"`
	EventType   string `json:"event_type,omitempty"`
	JobID       string `json:"job_id,omitempty"`
	EventSeq    int64  `json:"event_seq,omitempty"`
	Target      string `json:"target"`
	Status      string `json:"status"`
	Attempts    int    `json:"attempts"`
	NextRetryAt int64  `json:"next_retry_at"`
	LastError   string `json:"last_error,omitempty"`
	CreatedAt   int64  `json:"created_at"`
	UpdatedAt   int64  `json:"updated_at"`
}

// GetDelivery fetches GET /v1/notify/deliveries/{id}.
func (c *Client) GetDelivery(id int64) (DeliveryStatus, error) {
	var out DeliveryStatus
	err := c.doJSON(http.MethodGet, "/v1/notify/deliveries/"+strconv.FormatInt(id, 10), nil, &out)
	return out, err
}

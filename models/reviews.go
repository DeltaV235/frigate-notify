package models

type MQTTReview struct {
	Before struct {
		Review
	} `json:"before,omitempty"`
	After struct {
		Review
	} `json:"after,omitempty"`
	Type string `json:"type"`
}

type Review struct {
	ID        string  `json:"id"`
	Camera    string  `json:"camera"`
	StartTime float64 `json:"start_time"`
	EndTime   float64 `json:"end_time"`
	Severity  string  `json:"severity"`
	ThumbPath string  `json:"thumb_path"`
	Data      struct {
		Detections []string       `json:"detections"`
		Objects    []string       `json:"objects"`
		SubLabels  []string       `json:"sub_labels"`
		Zones      []string       `json:"zones"`
		Audio      []string       `json:"audio"`
		Metadata   ReviewMetadata `json:"metadata"`
	}
}

// ReviewMetadata stores the GenAI-generated description of a review
// Frigate populates this asynchronously once a review has ended
type ReviewMetadata struct {
	Title                string   `json:"title"`
	Scene                string   `json:"scene"`
	ShortSummary         string   `json:"shortSummary"`
	Confidence           float64  `json:"confidence"`
	OtherConcerns        []string `json:"other_concerns"`
	PotentialThreatLevel int      `json:"potential_threat_level"`
}

// Empty reports whether no GenAI description is available for a review
func (m ReviewMetadata) Empty() bool {
	return m.Title == "" && m.ShortSummary == "" && m.Scene == ""
}

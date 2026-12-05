package pulse

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"math"
)

func (r *Runner) recordAdmissionLocked(id, fingerprint string) {
	if len(r.reflectiveAdmissions) == MaxReflectiveAdmissionHistory {
		copy(r.reflectiveAdmissions, r.reflectiveAdmissions[1:])
		r.reflectiveAdmissions = r.reflectiveAdmissions[:MaxReflectiveAdmissionHistory-1]
	}
	r.reflectiveAdmissions = append(r.reflectiveAdmissions, ReflectiveAdmission{ID: id, Fingerprint: fingerprint})
}

func evidenceFingerprint(item ReflectiveEvidence) string {
	digest := sha256.New()
	digest.Write([]byte(item.Kind))
	digest.Write([]byte{0})
	digest.Write([]byte(item.Summary))
	var weight [8]byte
	binary.BigEndian.PutUint64(weight[:], math.Float64bits(item.Weight))
	digest.Write(weight[:])
	return hex.EncodeToString(digest.Sum(nil))
}

func admissionFingerprint(admissions []ReflectiveAdmission, id string) (string, bool) {
	for index := len(admissions) - 1; index >= 0; index-- {
		if admissions[index].ID == id {
			return admissions[index].Fingerprint, true
		}
	}
	return "", false
}

func validReflectiveAdmissions(input []ReflectiveAdmission) []ReflectiveAdmission {
	start := 0
	if len(input) > MaxReflectiveAdmissionHistory {
		start = len(input) - MaxReflectiveAdmissionHistory
	}
	result := make([]ReflectiveAdmission, 0, len(input)-start)
	for _, admission := range input[start:] {
		if admission.ID != "" && len(admission.Fingerprint) == sha256.Size*2 {
			result = append(result, admission)
		}
	}
	return result
}

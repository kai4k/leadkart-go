package commercesettings

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/drugschedule"
)

// KeyScheduleClasses is the changed-key name of an edit to the drug schedule
// class list.
const KeyScheduleClasses = commercepolicy.ScheduleClassesKey

// ErrScheduleClassNotFound means there is no class with that id in the company's
// list. Map to 404.
var ErrScheduleClassNotFound = errors.New("commercesettings: drug schedule class not found")

// ErrScheduleClassNameTaken means reactivating a class whose label an ACTIVE class now holds: a label
// is unique among active classes only (ADR 0073 addendum), so the old class cannot come back under
// it. Map to 409.
var ErrScheduleClassNameTaken = errors.New("commercesettings: an active drug schedule class already has this label")

// CodeScheduleInUse is the refusal of turning drug_schedule.mode off while a
// product still carries a schedule class.
const CodeScheduleInUse = "schedule_in_use"

// AddScheduleClassInput is a new entry for the company's class list.
type AddScheduleClassInput struct {
	ID    string
	Label string
	// PrescriptionSchedule is H, H1, X or "" (none).
	PrescriptionSchedule drugschedule.Schedule
	Reason               string
	Actor                Actor
	Now                  time.Time
}

// AddScheduleClass adds a class. The same label (any case) as an ACTIVE class is refused as a
// duplicate; an inactive (deleted) class frees its label.
func (s *Settings) AddScheduleClass(in AddScheduleClassInput) error {
	if _, err := uuid.Parse(in.ID); err != nil {
		return fmt.Errorf("%w: drug schedule class id not a valid uuid", ErrInvalid)
	}
	errs := commercepolicy.CheckScheduleClassLabel(in.Label)
	reason, rerr := checkReason(in.Reason, true)
	mergeReasonErr(errs, rerr)
	checkPrescriptionSchedule(errs, in.PrescriptionSchedule)
	label := commercepolicy.NormalizeScheduleLabel(in.Label)
	if slices.ContainsFunc(s.policy.DrugSchedule.Classes, func(c commercepolicy.ScheduleClass) bool {
		return c.Active && commercepolicy.SameScheduleLabel(c.Label, label)
	}) {
		errs["label"] = append(errs["label"], commercepolicy.CodeDuplicate)
	}
	if len(s.policy.DrugSchedule.Classes) >= commercepolicy.MaxScheduleClasses {
		errs["label"] = append(errs["label"], commercepolicy.CodeTooMany)
	}
	if err := errs.Err(); err != nil {
		return err
	}
	next := s.policy.Clone()
	next.DrugSchedule.Classes = append(next.DrugSchedule.Classes, commercepolicy.ScheduleClass{
		ID: in.ID, Label: label, Active: true, PrescriptionSchedule: in.PrescriptionSchedule,
	})
	commercepolicy.SortScheduleClasses(next.DrugSchedule.Classes)
	s.policy = next
	s.commit(in.Actor, reason, []string{KeyScheduleClasses}, in.Now)
	return nil
}

// RenameScheduleClassInput changes a class; products keep it (they hold its id).
type RenameScheduleClassInput struct {
	ID    string
	Label string
	// PrescriptionSchedule nil keeps the class's schedule; "" clears it.
	PrescriptionSchedule *drugschedule.Schedule
	Reason               string
	Actor                Actor
	Now                  time.Time
}

// RenameScheduleClass changes a class's label and schedule. Changing neither is a no-op.
func (s *Settings) RenameScheduleClass(in RenameScheduleClassInput) error {
	idx := slices.IndexFunc(s.policy.DrugSchedule.Classes, func(c commercepolicy.ScheduleClass) bool { return c.ID == in.ID })
	if idx < 0 {
		return ErrScheduleClassNotFound
	}
	label := commercepolicy.NormalizeScheduleLabel(in.Label)
	schedule := s.policy.DrugSchedule.Classes[idx].PrescriptionSchedule
	if in.PrescriptionSchedule != nil {
		schedule = *in.PrescriptionSchedule
	}
	if label == s.policy.DrugSchedule.Classes[idx].Label && schedule == s.policy.DrugSchedule.Classes[idx].PrescriptionSchedule {
		return nil
	}
	errs := commercepolicy.CheckScheduleClassLabel(in.Label)
	reason, rerr := checkReason(in.Reason, true)
	mergeReasonErr(errs, rerr)
	checkPrescriptionSchedule(errs, schedule)
	for i, o := range s.policy.DrugSchedule.Classes {
		if i != idx && s.policy.DrugSchedule.Classes[idx].Active && o.Active && commercepolicy.SameScheduleLabel(o.Label, label) {
			errs["label"] = append(errs["label"], commercepolicy.CodeDuplicate)
		}
	}
	if err := errs.Err(); err != nil {
		return err
	}
	next := s.policy.Clone()
	next.DrugSchedule.Classes[idx].Label = label
	next.DrugSchedule.Classes[idx].PrescriptionSchedule = schedule
	commercepolicy.SortScheduleClasses(next.DrugSchedule.Classes)
	s.policy = next
	s.commit(in.Actor, reason, []string{KeyScheduleClasses}, in.Now)
	return nil
}

func checkPrescriptionSchedule(errs commercepolicy.FieldErrors, s drugschedule.Schedule) {
	if !commercepolicy.IsPrescriptionSchedule(s) {
		errs["prescription_schedule"] = append(errs["prescription_schedule"], commercepolicy.CodeNotAnOption)
	}
}

// SetScheduleClassActiveInput moves a class between active and inactive. A class is never
// deleted (ADR 0073): products refer to it by id and keep it.
type SetScheduleClassActiveInput struct {
	ID     string
	Active bool
	Reason string
	Actor  Actor
	Now    time.Time
}

// DeactivateScheduleClass makes a class inactive: it can no longer be set on a product, and a
// product that already carries it keeps it. Idempotent: an inactive class is a no-op (no new
// policy version).
func (s *Settings) DeactivateScheduleClass(in SetScheduleClassActiveInput) error {
	in.Active = false
	return s.setScheduleClassActive(in)
}

// ReactivateScheduleClass makes an inactive class selectable again. Idempotent.
func (s *Settings) ReactivateScheduleClass(in SetScheduleClassActiveInput) error {
	in.Active = true
	return s.setScheduleClassActive(in)
}

func (s *Settings) setScheduleClassActive(in SetScheduleClassActiveInput) error {
	idx := slices.IndexFunc(s.policy.DrugSchedule.Classes, func(c commercepolicy.ScheduleClass) bool { return c.ID == in.ID })
	if idx < 0 {
		return ErrScheduleClassNotFound
	}
	if s.policy.DrugSchedule.Classes[idx].Active == in.Active {
		return nil
	}
	if in.Active {
		for i, o := range s.policy.DrugSchedule.Classes {
			if i != idx && o.Active && commercepolicy.SameScheduleLabel(o.Label, s.policy.DrugSchedule.Classes[idx].Label) {
				return ErrScheduleClassNameTaken
			}
		}
	}
	reason, err := checkReason(in.Reason, true)
	if err != nil {
		return err
	}
	next := s.policy.Clone()
	next.DrugSchedule.Classes[idx].Active = in.Active
	s.policy = next
	s.commit(in.Actor, reason, []string{KeyScheduleClasses}, in.Now)
	return nil
}

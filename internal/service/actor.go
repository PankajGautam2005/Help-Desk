package service

import "helpdesk/internal/model"

// Actor is the authenticated user performing an operation. Handlers build it from the
// JWT principal so services can enforce ownership and role rules without importing HTTP code.
type Actor struct {
	ID   uint
	Role model.UserRole
}

// IsStaff reports whether the actor has staff-level access (staff or admin).
func (a Actor) IsStaff() bool {
	return a.Role == model.RoleStaff || a.Role == model.RoleAdmin
}

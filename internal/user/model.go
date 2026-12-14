// Package user manages users and roles (one role per user).
package user

import (
	"time"

	"github.com/google/uuid"
)

const (
	RoleSystemAdmin = "system_admin"

	StatusActive   = "active"
	StatusDisabled = "disabled"
)

type Role struct {
	ID          uuid.UUID `json:"id"`
	Code        string    `json:"code"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	IsSystem    bool      `json:"is_system"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type User struct {
	ID          uuid.UUID  `json:"id"`
	Email       string     `json:"email"`
	Name        string     `json:"name"`
	AvatarURL   string     `json:"avatar_url"`
	GoogleSub   *string    `json:"-"`
	Role        Role       `json:"role"`
	Status      string     `json:"status"`
	Timezone    string     `json:"timezone"`
	LastLoginAt *time.Time `json:"last_login_at"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

func (u *User) IsActive() bool      { return u.Status == StatusActive }
func (u *User) IsSystemAdmin() bool { return u.Role.Code == RoleSystemAdmin }

type ListFilter struct {
	Query    string // matches email or name
	RoleCode string
	Status   string
	Limit    int
	Offset   int
}

package model

import (
	"fmt"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Rules are ordered: the first enabled exact match wins. Empty source/model
// matches any value. Policies live outside users so self-service cannot edit them.
type UserRoutingRule struct {
	SourceGroup string `json:"source_group"`
	Model       string `json:"model"`
	TargetGroup string `json:"target_group"`
	Enabled     bool   `json:"enabled"`
}

type UserRoutingPolicy struct {
	UserID int    `gorm:"primaryKey;autoIncrement:false" json:"user_id"`
	Rules  string `gorm:"type:text;not null" json:"-"`
}

// UserAttribute is private admin metadata, never part of the self-service User DTO.
type UserAttribute struct {
	UserID    int    `gorm:"primaryKey;autoIncrement:false"`
	Attribute string `gorm:"primaryKey;size:64"`
}

type AttributeRoutingPolicy struct {
	Attribute string `gorm:"primaryKey;size:64"`
	Rules     string `gorm:"type:text;not null"`
}

const EnterpriseAttribute = "enterprise"

// Explicit order keeps precedence deterministic when more attributes are added.
var routingAttributes = []string{EnterpriseAttribute}

var userRoutingCache = struct {
	sync.RWMutex
	policies map[int][]UserRoutingRule
	members  map[UserAttribute]bool
	shared   map[string][]UserRoutingRule
}{policies: make(map[int][]UserRoutingRule), members: make(map[UserAttribute]bool), shared: make(map[string][]UserRoutingRule)}

// Serializes refresh and saves so an older database read cannot replace a save.
var userRoutingWriteMu sync.Mutex

func GetUserRoutingRules(userID int) ([]UserRoutingRule, error) {
	var policies []UserRoutingPolicy
	if err := DB.Where("user_id = ?", userID).Find(&policies).Error; err != nil {
		return nil, err
	}
	rules := []UserRoutingRule{}
	if len(policies) > 0 {
		if err := common.UnmarshalJsonStr(policies[0].Rules, &rules); err != nil {
			return nil, err
		}
	}
	return rules, nil
}

func CachedUserRoutingRules(userID int) []UserRoutingRule {
	userRoutingCache.RLock()
	defer userRoutingCache.RUnlock()
	rules := append([]UserRoutingRule(nil), userRoutingCache.policies[userID]...)
	for _, attr := range routingAttributes {
		if userRoutingCache.members[UserAttribute{UserID: userID, Attribute: attr}] {
			rules = append(rules, userRoutingCache.shared[attr]...)
		}
	}
	return rules
}

func CachedAdminAttributes(id int) []string {
	userRoutingCache.RLock()
	defer userRoutingCache.RUnlock()
	var attrs []string
	for _, attr := range routingAttributes {
		if userRoutingCache.members[UserAttribute{UserID: id, Attribute: attr}] {
			attrs = append(attrs, attr)
		}
	}
	return attrs
}

func GetEnterpriseRoutingRules() ([]UserRoutingRule, error) {
	var row AttributeRoutingPolicy
	if err := DB.Where("attribute = ?", EnterpriseAttribute).Find(&row).Error; err != nil {
		return nil, err
	}
	rules := []UserRoutingRule{}
	if row.Attribute != "" {
		if err := common.UnmarshalJsonStr(row.Rules, &rules); err != nil {
			return nil, err
		}
	}
	return rules, nil
}

func SaveUserRoutingRules(userID int, rules []UserRoutingRule) error {
	return saveRouting([]int{userID}, "apply", rules, false)
}

func BatchUserRouting(ids []int, action string, rules []UserRoutingRule, actorRole int) error {
	if actorRole != common.RoleRootUser || (action != "enterprise" && action != "apply" && action != "clear") {
		return gorm.ErrInvalidData
	}
	return saveRouting(ids, action, rules, true)
}

func SetEnterpriseAttribute(ids []int, enabled bool) error {
	userRoutingWriteMu.Lock()
	defer userRoutingWriteMu.Unlock()
	err := DB.Transaction(func(tx *gorm.DB) error {
		if err := lockAttributeTargets(tx, ids); err != nil {
			return err
		}
		if enabled {

			rows := make([]UserAttribute, 0, len(ids))
			for _, id := range ids {
				rows = append(rows, UserAttribute{UserID: id, Attribute: EnterpriseAttribute})
			}
			return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&rows).Error
		}

		return tx.Where("attribute = ? AND user_id IN ?", EnterpriseAttribute, ids).Delete(&UserAttribute{}).Error
	})
	if err != nil {
		return err
	}
	userRoutingCache.Lock()
	defer userRoutingCache.Unlock()
	for _, id := range ids {
		key := UserAttribute{UserID: id, Attribute: EnterpriseAttribute}
		if enabled {
			userRoutingCache.members[key] = true
		} else {
			delete(userRoutingCache.members, key)
		}
	}
	return nil
}

func lockAttributeTargets(tx *gorm.DB, ids []int) error {
	var users []User
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").Where("id IN ?", ids).Order("id").Find(&users).Error; err != nil {
		return err
	}
	if len(users) != len(ids) {
		return gorm.ErrRecordNotFound
	}
	return nil
}

func saveRouting(ids []int, action string, rules []UserRoutingRule, validateTargets bool) error {
	data, err := common.Marshal(rules)
	if err != nil {
		return err
	}
	userRoutingWriteMu.Lock()
	defer userRoutingWriteMu.Unlock()
	err = DB.Transaction(func(tx *gorm.DB) error {
		if validateTargets && len(ids) > 0 {
			if err := lockAttributeTargets(tx, ids); err != nil {
				return err
			}
		}
		switch action {
		case "enterprise":
			return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "attribute"}}, DoUpdates: clause.AssignmentColumns([]string{"rules"})}).Create(&AttributeRoutingPolicy{Attribute: EnterpriseAttribute, Rules: string(data)}).Error
		case "clear", "apply":
			if len(rules) == 0 {
				return tx.Where("user_id IN ?", ids).Delete(&UserRoutingPolicy{}).Error
			}
			rows := make([]UserRoutingPolicy, 0, len(ids))
			for _, id := range ids {
				rows = append(rows, UserRoutingPolicy{UserID: id, Rules: string(data)})
			}
			return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "user_id"}}, DoUpdates: clause.AssignmentColumns([]string{"rules"})}).Create(&rows).Error
		default:
			return gorm.ErrInvalidData
		}
	})
	if err != nil {
		return err
	}
	userRoutingCache.Lock()
	defer userRoutingCache.Unlock()
	copyRules := append([]UserRoutingRule(nil), rules...)
	if action == "enterprise" {
		userRoutingCache.shared[EnterpriseAttribute] = copyRules
		return nil
	}
	for _, id := range ids {
		if len(rules) == 0 {
			delete(userRoutingCache.policies, id)
		} else {
			userRoutingCache.policies[id] = copyRules
		}
	}
	return nil
}

func RefreshUserRoutingPolicies() error {
	userRoutingWriteMu.Lock()
	defer userRoutingWriteMu.Unlock()
	var policies []UserRoutingPolicy
	var memberships []UserAttribute
	var attributes []AttributeRoutingPolicy
	if err := DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Find(&policies).Error; err != nil {
			return err
		}
		if err := tx.Find(&memberships).Error; err != nil {
			return err
		}
		return tx.Find(&attributes).Error
	}); err != nil {
		return err
	}
	members := make(map[UserAttribute]bool, len(memberships))
	for _, row := range memberships {
		members[row] = true
	}
	shared := make(map[string][]UserRoutingRule, len(attributes))
	for _, row := range attributes {
		var rules []UserRoutingRule
		if err := common.UnmarshalJsonStr(row.Rules, &rules); err != nil {
			return err
		}
		shared[row.Attribute] = rules
	}
	updated := make(map[int][]UserRoutingRule, len(policies))
	for _, policy := range policies {
		var rules []UserRoutingRule
		if err := common.UnmarshalJsonStr(policy.Rules, &rules); err != nil {
			return fmt.Errorf("invalid user routing policy %d: %w", policy.UserID, err)
		}
		updated[policy.UserID] = rules
	}
	userRoutingCache.Lock()
	userRoutingCache.policies = updated
	userRoutingCache.members = members
	userRoutingCache.shared = shared
	userRoutingCache.Unlock()
	return nil
}

func SyncUserRoutingPolicies() {
	for range time.NewTicker(30 * time.Second).C {
		if err := RefreshUserRoutingPolicies(); err != nil {
			// Keep the last complete snapshot; never silently remove routing on failure.
			common.SysError("user routing policy refresh failed: " + err.Error())
		}
	}
}

package model

import (
	"context"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
)

// GetGeminiDiscoveryChannels never selects a channel outside the caller's groups.
func GetGeminiDiscoveryChannels(ctx context.Context, names, groups []string, userGroup string) (map[string]*Channel, error) {
	result := make(map[string]*Channel)
	if len(names) == 0 || len(groups) == 0 {
		return result, nil
	}
	var rows []struct {
		Model     string
		ChannelId int
		Group     string
	}
	err := DB.WithContext(ctx).Table("abilities").Select("abilities.model, abilities.channel_id, abilities."+commonGroupCol).
		Joins("JOIN channels ON channels.id = abilities.channel_id").
		Where("abilities.model IN ? AND abilities."+commonGroupCol+" IN ? AND abilities.enabled = ? AND channels.status = ? AND channels.type = ?", names, groups, true, common.ChannelStatusEnabled, constant.ChannelTypeGemini).
		Order("COALESCE(abilities.priority, 0) DESC").Order("abilities.weight DESC").Order("abilities.channel_id ASC").Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	channels := make(map[int]*Channel)
	for _, row := range rows {
		if result[row.Model] != nil || IsChannelGroupCooled(row.ChannelId, row.Group) {
			continue
		}
		ch, ok := channels[row.ChannelId]
		if !ok {
			ch = &Channel{}
			err = DB.WithContext(ctx).First(ch, "id = ?", row.ChannelId).Error
			if err != nil {
				return nil, err
			}
			channels[row.ChannelId] = ch
		}
		if ch.Status != common.ChannelStatusEnabled {
			continue
		}
		if _, excluded := buildChannelExcludedUserGroupSet(ch)[userGroup]; excluded {
			continue
		}
		result[row.Model] = ch
	}
	return result, nil
}

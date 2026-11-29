package authz

var TopUpsVerify = Permission{Resource: "topups", Action: "verify"}

func init() {
	RegisterResource(ResourceDefinition{
		Resource: "topups", LabelKey: "Top-ups",
		Actions: []ActionDefinition{{
			Action: "verify", LabelKey: "Verify top-up payment",
			DescriptionKey: "Check only whether a top-up order exists and is paid.",
			DefaultRoles:   []string{BuiltInRoleBot},
		}},
	})
}

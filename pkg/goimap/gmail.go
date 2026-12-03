package imap

type GmailCategory string

const (
	GmailCategoryPrimary    GmailCategory = "primary"
	GmailCategorySocial     GmailCategory = "social"
	GmailCategoryPromotions GmailCategory = "promotions"
	GmailCategoryUpdates    GmailCategory = "updates"
	GmailCategoryForums     GmailCategory = "forums"
)

var GmailTabCategories = []GmailCategory{
	GmailCategoryUpdates,
	GmailCategorySocial,
	GmailCategoryPromotions,
	GmailCategoryForums,
}

func (c GmailCategory) Valid() bool {
	if c == GmailCategoryPrimary {
		return true
	}
	for _, tab := range GmailTabCategories {
		if c == tab {
			return true
		}
	}
	return false
}

func (c GmailCategory) RawQuery() string {
	return "category:" + string(c)
}

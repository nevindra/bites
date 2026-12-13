package bites_test

import "github.com/nevindra/bites"

// The names budget_test.go has, as the rows that moved here call them.

type (
	budgetIn         = bites.BudgetIn
	budgetOut        = bites.BudgetOut
	budgetAuthedIn   = bites.BudgetAuthedIn
	budgetProvidedIn = bites.BudgetProvidedIn
	budgetUser       = bites.BudgetUser
	noopObserver     = bites.NoopObserver
)

const typedBody = bites.TypedBody

var (
	memRig              = bites.MemRig
	memRigWith          = bites.MemRigWith
	keepAlive           = bites.KeepAlive
	post                = bites.Post
	postWith            = bites.PostWith
	postAuth            = bites.PostAuth
	formPost            = bites.FormPost
	budgetHandler       = bites.BudgetHandler
	budgetAuthedHandler = bites.BudgetAuthedHandler
	budgetValidHandler  = bites.BudgetValidHandler
	budgetFormHandler   = bites.BudgetFormHandler
	budgetOptHandler    = bites.BudgetOptHandler
	budgetSessionOf     = bites.BudgetSessionOf
	budgetCallerOf      = bites.BudgetCallerOf
	budgetStatic        = bites.BudgetStatic
	readsHeader         = bites.ReadsHeader
	readsClient         = bites.ReadsClient
	passThrough         = bites.PassThrough
)

const raceEnabled = bites.RaceEnabled

var newWith = bites.NewWith

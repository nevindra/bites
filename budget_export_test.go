package bites

// The rig and the fixtures of the allocation budget, for the rows that measure a subpackage. Those
// rows are in the external test package, because a test of this package cannot import a package
// that imports it.

type (
	BudgetIn         = budgetIn
	BudgetOut        = budgetOut
	BudgetAuthedIn   = budgetAuthedIn
	BudgetProvidedIn = budgetProvidedIn
	BudgetUser       = budgetUser
	NoopObserver     = noopObserver
)

var (
	MemRig                = memRig
	NewWith               = newWith
	MemRigWith            = memRigWith
	TCPRig                = tcpRig
	Post                  = post
	PostAuth              = postAuth
	FormPost              = formPost
	Quiet                 = quiet
	BudgetHandler         = budgetHandler
	BudgetAuthedHandler   = budgetAuthedHandler
	BudgetValidHandler    = budgetValidHandler
	BudgetFormHandler     = budgetFormHandler
	BudgetOptHandler      = budgetOptHandler
	BudgetSessionOf       = budgetSessionOf
	BudgetCallerOf        = budgetCallerOf
	BudgetStatic          = &budgetStatic
	ReadsHeader           = readsHeader
	ReadsClient           = readsClient
	PassThrough           = passThrough
	WaitComponentsStarted = waitComponentsStarted
)

// PlainOf is the part of a BudgetProvidedIn that BudgetHandler takes.
func PlainOf(in BudgetProvidedIn) BudgetIn { return in.plain() }

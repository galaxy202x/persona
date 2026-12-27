package db

// todosTable is the table that holds every to-do, tasks and personal items alike. It is the only place that spells the
// name: every query of the table is built in this package from the constant, so the storage split (#34278) changes the
// table behind one name. The few strings that must keep saying the old name, to tell an unsplit database, are listed
// with their reasons in archguard's TestTodosTableStaysInDB, which keeps the name out of everything else.
const todosTable = "todos"

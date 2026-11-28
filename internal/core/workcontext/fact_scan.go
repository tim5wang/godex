package workcontext

// scanFactRow scans the standard fact column set.
func scanFactRow(scanner interface{ Scan(...any) error }) (Fact, error) {
	var item Fact
	err := scanner.Scan(&item.ID, &item.ContextID, &item.Title, &item.Content, &item.Kind, &item.Status,
		&item.Scope, &item.Subject, &item.Predicate, &item.Source, &item.SourceExcerpt, &item.SourceRevision,
		&item.SourceSessionID, &item.SourceTurnID, &item.SourceTranscript,
		&item.ObservedAt, &item.VerifiedAt, &item.Provenance, &item.SupersedesID, &item.MemoryCandidateID,
		&item.Version, &item.CreatedAt, &item.ValidUntil, &item.Frozen, &item.LastReferencedAt)
	if err != nil {
		return Fact{}, err
	}
	return item, nil
}


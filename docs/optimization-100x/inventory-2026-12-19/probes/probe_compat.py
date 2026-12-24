"""Adapt only the call into the internal, package-private planning function."""

def policy_source(src, path):
    original = path.read_text()
    implementation = (src / 'internal/replenish/candidates.go').read_text()
    if 'func (r *Run) planCandidates(' not in implementation:
        if 'func (r *Run) candidates(' not in implementation:
            raise ValueError('unexpected candidate planner API')
        return original
    for old, new in (
        ('run.candidates("cpa", p, items, o, attempted)',
         'run.planCandidates("cpa", p, inventory.TargetStock{Activity: items}, o, attempted)'),
        ('got[j].ID != want[j]', 'got[j].ID() != want[j]'),
    ):
        if original.count(old) != 1:
            raise ValueError('unexpected planner probe source')
        original = original.replace(old, new)
    return original

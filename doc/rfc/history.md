# History

How the server lists changesets, and those that changed one file, without reading
all of them.

Following parents one object at a time would be slow. The server therefore keeps
a small ancestry record beside each changeset. It lists the 32 nearest ancestors
and one much further back, so listing history needs few reads, and asking
whether one changeset contains another takes a number of steps that grows only
with the logarithm of the distance. The records are immutable, so servers can
cache them freely, and they can be rebuilt from the changesets.

`scm log --file` lists the changesets that changed one file. Nothing extra is
stored for it. The server walks the history and looks for the path in each
changeset's list of changed paths, so the time it takes grows with the length of
the history, and not with how often the file changed. It searches about 500
changesets a second, measured with 30 ms added to each blob store call and
nothing cached. One call searches a limited number of changesets and says where
to continue. A page can therefore be empty without being the last. There
is no index of paths ([#60](https://github.com/behinddwalls/scm/issues/60)).

..
  Normally, there are no heading levels assigned to certain characters as the structure is
  determined from the succession of headings. However, this convention is used in Python’s
  Style Guide for documenting which you may follow:

  # with overline, for parts
  * for chapters
  = for sections
  - for subsections
  ^ for subsubsections
  " for paragraphs

#####################
Restoring from backup
#####################

Restoring from a snapshot
=========================

Restoring a snapshot is as easy as it sounds, just use the following
command to restore the contents of the latest snapshot to
``/tmp/restore``:

.. code-block:: console

    $ restic -r /srv/restic-repo restore 79766175 --target /tmp/restore
    enter password for repository:
    restoring snapshot of [/home/user/work] at 2015-05-08 21:40:19.884408621 +0200 CEST to /tmp/restore

Use the word ``latest`` to restore the latest snapshot. You can also combine
``latest`` with the ``--host`` and ``--path`` filters to choose the latest
snapshot for a specific host, path or both:

.. code-block:: console

    $ restic -r /srv/restic-repo restore latest --path /home/art --host luigi --target /tmp/restore
    enter password for repository:
    restoring snapshot of [/home/art,/home/documents] at 2015-05-08 21:45:17.884408621 +0200 CEST to /tmp/restore

Note that the ``--path`` option is only used to select the snapshot to restore, not to
restrict the restore to a subset of files in the snapshot. This means that here the files
will be restored to ``/tmp/restore/home/art`` and ``/tmp/restore/home/documents``.

Use either ``--exclude`` or ``--include`` to restrict the restore to a subset of
files in the snapshot (the two are mutually exclusive). For example, to restore a single file:

.. code-block:: console

    $ restic -r /srv/restic-repo restore 79766175 --target /tmp/restore --include /home/user/work/foo
    enter password for repository:
    restoring snapshot of [/home/user/work] at 2015-05-08 21:40:19.884408621 +0200 CEST to /tmp/restore

This will restore the file to ``/tmp/restore/home/user/work/foo``.

To only restore a specific subfolder, you can use the ``<snapshot>:<subfolder>``
syntax, where ``snapshot`` is the ID of a snapshot (or the string ``latest``)
and ``subfolder`` is a path within the snapshot tree as shown by ``restic ls``.
Note that the subfolder syntax also affects options like ``--include`` and
``--exclude``, such that their arguments should be specified relative to
``subfolder`` (e.g. ``/foo`` instead of ``/home/user/work/foo``).

.. code-block:: console

    $ restic -r /srv/restic-repo restore 79766175:/home/user/work --target /tmp/restore --include /foo
    enter password for repository:
    restoring snapshot of [/home/user/work] at 2015-05-08 21:40:19.884408621 +0200 CEST to /tmp/restore

This will restore the file ``/home/user/work/foo`` to ``/tmp/restore/foo``.

You can use the command ``restic ls latest`` or ``restic find foo`` to find the
path to the file within the snapshot. Pass that path to ``--include`` verbatim
when restoring the full snapshot; with ``<snapshot>:<subfolder>``, use a path relative
to ``subfolder`` as in the example above.

There are case-insensitive variants of ``--exclude`` and ``--include`` called
``--iexclude`` and ``--iinclude``. These options will behave the same way but
ignore the casing of paths.

There are also ``--include-file``, ``--exclude-file``, ``--iinclude-file`` and
``--iexclude-file`` flags that read the include and exclude patterns from a file.

Restoring symbolic links on Windows is only possible when the user has the
``SeCreateSymbolicLinkPrivilege`` privilege or is running as administrator. This is a
restriction of Windows, not restic.

Restoring full security descriptors on Windows is only possible when the user has the
``SeRestorePrivilege``, ``SeSecurityPrivilege`` and ``SeTakeOwnershipPrivilege``
privileges or is running as administrator. This is a restriction of Windows, not restic.
If not all of these privileges are available, only the DACL is restored.

A file that had holes when it was backed up (this build marks it with the
``unix.sparse`` generic attribute) is restored as a sparse file again, if it
goes into a new file: restic leaves each run of zero bytes at the start of
each of its chunks as a hole. Every other file is fully allocated, zeros and
all, so that a swap file or a preallocated database file comes back usable; in
a snapshot made by this build (or by BackOtter's rustic), an existing file whose
contents are right already but that has holes gets them filled on Linux (not
on ZFS, on btrfs but for a no-copy-on-write file, or on bcachefs, which don't
compress what ``fallocate`` allocates; there only a NOCOW file, a swap file, is
preallocated). Use ``restore --sparse`` to make holes in every new file, if supported
by the filesystem. A file that exists already is never restored sparse, since
a hole would leave its old contents in place. Reading from a hole returns the
original zero bytes, but it does not consume disk space. Note that the exact
location of the holes can differ from those in the original file, as their
location is determined while restoring and is not stored explicitly.

Restoring extended file attributes
----------------------------------

By default, all extended attributes for files are restored.

Use either ``--exclude-xattr`` or ``--include-xattr`` (not both) to control which extended
attributes are restored for files in the snapshot. For example, to restore
user and security namespaced extended attributes for files:

.. code-block:: console

    $ restic -r /srv/restic-repo restore 79766175 --target /tmp/restore --include-xattr user.* --include-xattr security.*
    enter password for repository:
    restoring snapshot of [/home/user/work] at 2015-05-08 21:40:19.884408621 +0200 CEST to /tmp/restore

Restoring in-place
------------------

.. note::

    Restoring data in-place can leave files in a partially restored state if the ``restore``
    operation is interrupted. To ensure you can revert back to the previous state, create
    a current ``backup`` before restoring a different snapshot.

By default, the ``restore`` command overwrites already existing files at the target
directory. This behavior can be configured via the ``--overwrite`` option. The following
values are supported:

* ``--overwrite always`` (default): always overwrites already existing files. ``restore``
  will verify the existing file content and only restore mismatching parts to minimize
  downloads. Updates the metadata of all files.
* ``--overwrite if-changed``: like the previous case, but speeds up the file content check
  by assuming that files with matching size and modification time (mtime) are already up to date.
  In case of a mismatch, the full file content is verified. Updates the metadata of all files.
* ``--overwrite if-newer``: only overwrite existing files if the file in the snapshot has a
  newer modification time (mtime).
* ``--overwrite never``: never overwrite existing files.

Deleting files not in snapshot
------------------------------

When restoring into a directory that already contains files, it can be useful to remove all
files that do not exist in the snapshot. For this, pass the ``--delete`` option to the ``restore``
command. The command will then **delete all files** from the target directory that do not
exist in the snapshot.

.. warning::

    Always use the ``--dry-run -vv`` option to verify what would be deleted before running the actual
    command.

When specifying ``--include`` or ``--exclude`` options, only files or directories matched by those
options will be deleted. For example, the command
``restic -r /srv/restic-repo restore 79766175:/home/user/work --target /tmp/restore --include /foo --delete``
would only delete files within ``/tmp/restore/foo``.

When using ``--target`` and ``--delete`` then the ``restore`` command only works if either an ``--include``
or ``--exclude`` option is also specified. This ensures that you cannot accidentally delete
the whole system.

The ``--delete`` option also allows overwriting a non-empty directory if the snapshot contains a
file with the same name.

Making a target exactly the snapshot
------------------------------------

This build (BackOtter's restic, as BackOtter's rustic) has ``--exact``, which makes
a target that is there already exactly the snapshot, writing only what differs, so
that what is the same stays shared on a file system with snapshots or reflinks (a
btrfs snapshot of a tree restored before):

* it implies ``--delete`` and ``--overwrite always``: every existing file's
  contents are verified blob by blob, so a file of the same size and mtime with
  other contents is fixed;
* an existing file with other names (hard links) first gets a name of its own, a
  reflink clone of itself where the file system can (Linux's ``FICLONE``), else
  nothing (it is removed, and written whole), so that no write reaches the other
  names; the snapshot's own hard links are then made. A hard-linked file whose
  names in the target are already exactly the snapshot's, with its contents, is
  left as it is, inode and all. A file whose link can't be broken is an error,
  and is left as it is, flags included;
* an entry whose metadata (owner, mode, times, extended attributes, ACLs, flags)
  already matches is left untouched, so an exact restore over a matching tree
  moves no change time (but on the BSDs, which have no ``O_NOATIME``, on a mount
  with atimes the restore's own reads move atimes, which it sets back: mount
  such a target ``noatime``); a symbolic link to the same target, a FIFO or the
  same device stays; a flag that refuses changes (immutable, append-only) comes
  off only from what the restore changes (a directory once an entry is made,
  removed or renamed in it), and goes back if the node has it; a file whose
  hard link is broken gets its flags back on the names it keeps, outside the
  target too, but for the names of it that the snapshot hasn't got, which are
  removed. Otherwise an entry the snapshot hasn't got whose flags refuse its
  removal stays, with an error, and the directory's other such entries are
  still removed;
* an SELinux label that the node hasn't got is removed (elsewhere restic leaves
  it); a label that can't be removed is an error, and the labels SELinux refuses
  to remove (wherever it is active) are one error for the whole restore, with
  their count;
* the target itself gets the subfolder's own metadata when restoring
  ``<snapshot>:<subfolder>``.

``--clone-from PATH=DIR`` (with ``--exact`` only) walks the same snapshot's tree at
``PATH`` and takes every regular file there that ``DIR`` holds, with its size; a
file the restore would write whose contents (the list of its blobs) one of those
has is cloned whole from it (``FICLONE``) and then given its own metadata. The clone
is made in a new temporary file, compared with the file's blobs and renamed over the
file, so a clone that fails, or has other contents, leaves it as it was, and the
restore writes what differs.
Nothing at or below the target is cloned from, and no file onto itself. Only Linux
clones; elsewhere every file is written.

``--target-metadata`` gives the target the subfolder's own metadata, set last, even
when it isn't empty. Without it (and without ``--exact``) the target gets it only
when the restore creates it or finds it fresh, as a new file system's root.

Dry runs
--------

As restore operations can take a long time, it can be useful to perform a dry-run to
see what would be restored without having to run the full restore operation. The
restore command supports the ``--dry-run`` option and prints information about the
restored files when specifying ``--verbose=2``.

.. code-block:: console

    $ restic -r /srv/restic-repo restore --target /tmp/restore --dry-run --verbose=2 latest

    unchanged /restic/internal/walker/walker.go with size 2.812 KiB
    updated   /restic/internal/walker/walker_test.go with size 11.143 KiB
    restored  /restic/restic with size 35.318 MiB
    restored  /restic
    [...]
    Summary: Restored 9072 files/dirs (153.597 MiB) in 0:00

Files with already up to date content are reported as ``unchanged``. Files whose content
was modified are ``updated`` and files that are new are shown as ``restored``. Directories
and other file types like symlinks are always reported as ``restored``.

To reliably determine which files would be updated, a dry-run also verifies the content of
already existing files according to the specified overwrite behavior. To skip these checks
either specify ``--overwrite never`` or specify a non-existing ``--target`` directory.

Restoring using mount
=====================

Browsing your backup as a regular file system is also very easy. First,
create a mount point such as ``/mnt/restic`` and then use the following
command to serve the repository with FUSE:

.. code-block:: console

    $ mkdir /mnt/restic
    $ restic -r /srv/restic-repo mount /mnt/restic
    enter password for repository:
    Now serving /srv/restic-repo at /mnt/restic
    Use another terminal or tool to browse the contents of this folder.
    When finished, quit with Ctrl-c here or umount the mountpoint.

Mounting repositories via FUSE is only possible on Linux, macOS and FreeBSD.
On Linux, the ``fuse`` kernel module needs to be loaded and the ``fusermount``
command needs to be in the ``PATH``. On macOS, you need `FUSE-T
<https://www.fuse-t.org/>`__ or `FUSE for macOS <https://osxfuse.github.io/>`__.
On FreeBSD, you may need to install FUSE and load the kernel module (``kldload fuse``).

.. note:: The mountpoint must not overlap the local repository directory.
   Using the repository directory itself, a subdirectory of it, or a parent
   of it as the mountpoint causes the FUSE server to read its own backend
   files through the new mount and deadlock the kernel. ``restic mount``
   detects this and refuses such mountpoints.

Restic supports storage and preservation of hard links. However, since
hard links exist in the scope of a filesystem by definition, restoring
hard links from a FUSE mount should be done by a program that preserves
hard links. A program that does so is ``rsync``, used with the option
``--hard-links``.

.. note:: ``restic mount`` is mostly useful if you want to restore just a few
   files out of a snapshot, or to check which files are contained in a snapshot.
   To restore many files or a whole snapshot, ``restic restore`` is the best
   alternative, often it is *significantly* faster.

Printing files to stdout
========================

Sometimes it's helpful to print files to stdout so that other programs can read
the data directly. This can be achieved by using the ``dump`` command, like this:

.. code-block:: console

    $ restic -r /srv/restic-repo dump latest production.sql | mysql

If you have saved multiple different things into the same repo, the ``latest``
snapshot may not be the right one. For example, consider the following
snapshots in a repository:

.. code-block:: console

    $ restic -r /srv/restic-repo snapshots
    ID        Date                 Host        Tags        Paths
    ----------------------------------------------------------------------
    562bfc5e  2018-07-14 20:18:01  mopped                  /home/user/file1
    bbacb625  2018-07-14 20:18:07  mopped                  /home/other/work
    e922c858  2018-07-14 20:18:10  mopped                  /home/other/work
    098db9d5  2018-07-14 20:18:13  mopped                  /production.sql
    b62f46ec  2018-07-14 20:18:16  mopped                  /home/user/file1
    1541acae  2018-07-14 20:18:18  mopped                  /home/other/work
    ----------------------------------------------------------------------

Here, restic would resolve ``latest`` to the snapshot ``1541acae``, which does
not contain the file you want to print at all (``production.sql``).  In this
case, you can pass restic the snapshot ID of the snapshot you like to restore:

.. code-block:: console

    $ restic -r /srv/restic-repo dump 098db9d5 production.sql | mysql

Or you can pass restic a path that should be used for selecting the latest
snapshot. The path must match a path printed in the "Paths" column,
e.g.:

.. code-block:: console

    $ restic -r /srv/restic-repo dump --path /production.sql latest production.sql | mysql

If a snapshot was backed up using relative paths, then the paths shown in the output
of ``snapshots`` may differ from the path layout inside the snapshot.
See :ref:`absolute-and-relative-paths` for details. Use ``ls`` to determine the correct path:

.. code-block:: console

    $ restic -r /srv/restic-repo ls e922c858
    snapshot e922c858 of [/home/other/work] at 2018-07-14 20:18:10.884408621 +0200 CEST by mopped filtered by []:
    /other
    /other/work

You can also ``dump`` the contents of a whole folder structure to
stdout. To retain the information about the files and folders restic will
output the contents in the tar (default) or zip format:

.. code-block:: console

    $ restic -r /srv/restic-repo dump latest /home/other/work > restore.tar

.. code-block:: console

    $ restic -r /srv/restic-repo dump -a zip latest /home/other/work > restore.zip

The folder content is then contained at ``/home/other/work`` within the archive.
To include the folder content at the root of the archive, you can use the ``<snapshot>:<subfolder>`` syntax:

.. code-block:: console

    $ restic -r /srv/restic-repo dump latest:/home/other/work / > restore.tar

You can also ``dump`` the contents of a selected snapshot and folder
structure to a file using the ``--target`` flag.

.. code-block:: console

    $ restic -r /srv/restic-repo dump latest / --target /home/linux.user/output.tar -a tar

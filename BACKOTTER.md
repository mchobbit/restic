# restic for BackOtter

This branch (`backotter`) is restic with a few patches that BackOtter's
rescue stick needs, kept on top of restic's latest release. It is not a
separate project: each patch is small, and the branch is rebased onto every
new restic release rather than merged.

## Defaults: stock restic's

For someone who isn't BackOtter, this build behaves as stock restic does
wherever stock restic's behaviour is not a bug, and adds metadata on top.
BackOtter passes options of its own for what it needs differently:
`backup --with-atime` (real access times; stock's default stores the mtime
in their place).  Owners are restored by their numeric IDs, as in stock
restic (`--ownership-by-name` maps names).

**Snapshots BackOtter didn't write.**  A snapshot whose program version
contains `+backotter` (`restic X.Y.Z+backotter.N`, rustic-bko's `rustic
vX.Y.Z+backotter.N`; `rewrite`, `repair snapshots`, `copy` and `tag` keep
the original's, and `recover`, whose snapshot holds trees of any origin,
writes none, as stock restic does, so its snapshot is not one) comes from
a build that records every attribute it can, so there a node without one
had none (no file flags, project ID 0, no holes; older builds left illumos
ACLs out, `illumos.acl`, below).  In any other snapshot
(stock restic's, stock rustic's) a missing attribute is unknown, and the
restore leaves what the target has, as stock restic does
(`data.Snapshot.FromBackOtter`, which the restorer asks of the snapshot it
restores; rustic-bko follows the same rule).  So, for a stock snapshot:
- a file whose contents match keeps its holes (no hole filling, S5);
- a directory the restore creates keeps the casefolding it inherited
  (ext4/f2fs `+F`), and on bcachefs a file or directory the project ID it
  inherited (S6, S8);
- restricting flags (immutable, append-only, undeletable) on what the
  restore finds in its way are left as they are, and the restore fails for
  that file as stock restic does (below, "Restoring over flags that refuse
  it").

- Metadata that stock restic doesn't back up, stored as generic attributes
  with OS-prefixed names, so stock restic can still read and restore every
  snapshot (it warns once about the unknown attributes and skips them):
  - `freebsd.file_flags`: FreeBSD's `chflags(1)` flags (`st_flags`), all
    but `SF_SNAPSHOT`.  On ZFS, which gives every file it creates or writes
    to `uarch` (`UF_ARCHIVE`, the DOS archive flag), only when they aren't
    `uarch` alone, and then even when they are none: a file whose archive
    flag was cleared keeps that, as 0, as with `linux.zfs_dos_flags`.
    Elsewhere whenever there are any, `uarch` alone too (no other file
    system sets it by itself), but not none.  A restore sets whatever the
    attribute holds.  What is on ZFS is looked up once per file system, by
    rustic-bko's rule, any of: statfs's `f_fstypename` is `zfs`;
    `lpathconf(2)` gives 512 for `_PC_MIN_HOLE_SIZE`, as ZFS before OpenZFS
    2.4 always does (FreeBSD 13 and 14, MidnightBSD 4); a file or directory
    answers ZFS's project ioctl, which it has on FreeBSD from OpenZFS 2.4 on.
    The last two are for a nullfs mount of ZFS, as a jail's, and new in
    0.20.0+backotter.7: until then a backup through nullfs lost every cleared
    archive flag, and on OpenZFS 2.4 and later every ZFS project ID.
    - Snapshots made that way don't have them: restored by any version, those
      files come back with `uarch`.  A new backup keeps them.
    - Such a snapshot has `uarch` alone recorded for the other files, which
      never matches on ZFS, so every `restore --exact` of it sets their
      metadata again.  That is harmless.
    - The first such backup after the upgrade writes the directories' tree
      blobs again, since `uarch` alone is no longer recorded and a cleared
      flag is.  File data isn't written again.
    - Not known to be ZFS, so a cleared archive flag is still lost: ZFS over
      NFS; and, from OpenZFS 2.4 on, through nullfs, a file that can't be
      opened (or whose directory can't), until another file of that file
      system could be.
  - `linux.inode_flags`: the `chattr(1)` flags (`FS_IOC_GETFLAGS`), limited to
    those a user can set.
  - `freebsd.acl_access`, `freebsd.acl_default`: POSIX.1e ACLs (UFS mounted
    `acls`), access and directories' default.
  - `freebsd.acl_nfs4`: NFSv4 ACLs (ZFS, UFS mounted `nfsv4acls`).
    An ACL that the backup may not read (`EACCES`, `EPERM`: an NFSv4 one
    that denies the user `read_acl`) is an error of its file, as an extended
    attribute that can't be read is ("incomplete metadata for ...", exit 3);
    only a file system without such ACLs (`EOPNOTSUPP`, `ENOTSUP`, `EINVAL`)
    is passed over quietly.  Up to 0.20.0+backotter.8 only the debug log had
    the refusal, and the node said the file had no ACL.
    `restore --exact` still takes a file whose ACL it may not read for one
    without, and leaves it untouched if all else matches.
  - `freebsd.system_extattrs`: extended attributes in the system namespace
    (restic itself keeps only the user namespace on FreeBSD).
  - `illumos.acl`: ZFS's ACLs on illumos (NFSv4-style ACEs).  An entry for
    a SID (a user or group with an ephemeral id, above 2147483647, and not
    `owner@`, `group@` or `everyone@`) has the SID too, in `"sid"`, which
    older readers ignore: `{"who":2147483650,"mask":1,"sid":"S-1-5-21-1111-2222-3333-1004"}`.
    The ACL the mode gives, entry for entry (`owner@`, `group@` and
    `everyone@`, as `acl_strip(3SEC)` builds it), is not kept: a new file's
    or directory's on ZFS, and that of one whose mode was set, whatever
    `aclmode` and `aclinherit` are, unless entries were added or its
    directory handed some down.  Nor is one without a `+` in `ls(1)` that
    says another mode than the file's.  illumos makes none, but a file made
    on Linux, in a dataset received from there, can have one: with
    `acltype=posix` ZFS builds the ACL there from the mode asked for, and
    then takes the umask off the mode alone, so a 0644 file has 0666's.
    Set after the mode, it would open the restored file to everyone.
    Up to 0.20.0+backotter.4 a backup left out
    every ACL that `ls(1)` shows no `+` for, though one can differ from the
    mode's: a log its group may append to but not write, a directory whose
    group may add files but delete none, `owner@` alone.  The restored file
    got the mode's, without a warning.  A snapshot's program version tells:
    restic's up to 0.20.0+backotter.4 and rustic's up to
    0.12.0+backotter.10 left them out (`data.Snapshot.MayLackACLs`).  Such
    a snapshot doesn't say which files had one, so where a node has no ACL
    `restore --exact` leaves one that the file has, as no difference; from
    a later one it takes it off, since the source had none.  So does every
    restore from a later one, before it sets the mode (`fs.ClearACLs`): a
    file with an ACL that no mode gives gets the mode's own, with `acl(2)`,
    and so does an extended attribute (`illumos.xattr_meta`).  `chmod(2)`
    alone takes every ACL off only under ZFS's default `aclmode=discard`.
    Under `passthrough` and `groupmask` it keeps the entries for a user or
    group and those to be handed down.  Under `restricted` it fails for a
    file with such entries, or whose `owner@` is denied, or isn't given,
    `write_acl`, `write_owner`, `write_attributes` or `write_xattr`.  An
    ACL that says a mode's rights in other entries, as OpenSolaris gave
    every file, is kept too: that costs a little space, never metadata.
    An ACL that the backup may not read (`EACCES`, `EPERM`: one that denies
    the user `read_acl`) is an error of its file, as an extended attribute
    that can't be read is ("incomplete metadata for ...", exit 3), and so is
    an extended attribute's; only a file system without such ACLs
    (`ENOSYS`, `ENOTSUP`, `EINVAL`) is passed over quietly.  A restore says
    so too of an ACL that should come off but may not be read, neither before
    nor after the mode is set (which can take it off): an error, or a warning
    when not running as root (S2).  Any other error there goes to the debug
    log only: an NFSv3 mount of a ZFS file system gives one (errno -1) for
    every file.  Up to 0.20.0+backotter.7 only the debug log had any of
    these, and the node said the file had no ACL.
    `restore --exact` still takes a file whose ACL, or an extended
    attribute's, it may not read for one without, and leaves it untouched if
    all else matches.  0.20.0+backotter.8 and .9 didn't: they set the
    metadata again, which could take that ACL off and give an extended
    attribute another owner.  Only another user's file or attribute is meant:
    ZFS lets the owner read the ACL, whatever it denies.
    Two kinds of file in a dataset that OpenZFS wrote on Linux with
    `acltype=posix` don't come back as they were there, as with earlier
    versions.  One whose ACL is narrower than its mode (`chmod 644 f;
    setfacl -m u:bob:rw f`, where bob's entry makes the mode 0664) comes
    back without it, so its group may write, as its mode says.  One whose
    directory hands down an entry for a user or group keeps its ACL, which
    can be wider than its mode.
  - `illumos.owner_sid`, `illumos.group_sid`: the SID a file's owner or
    group is, as a string (`"S-1-5-21-1111-2222-3333-1001"`), when its uid
    or gid is ephemeral.  See "SIDs on illumos" below.
  - `illumos.system_attributes`: illumos' system attributes (`chmod(1)`'s
    `S+v...`), as a mask, read and written through each file's
    `SUNWattr_rw` view, whenever they aren't what ZFS gives a new file
    (archive and av_modified), 0 included: a file whose archive or
    av_modified was cleared keeps that.  A restore writes a packed nvlist
    of the attributes' booleans alone, never the view it read: that would
    set the creation time too, which an immutable file refuses.  Each
    write names every attribute, and one the restore may not change
    refuses the whole write: for an owner who isn't root, setting nodump,
    appendonly, nounlink or immutable, and clearing av_modified, which
    writing the contents set (naming one without changing it needs no
    privilege).  So when the mask can't be written at once, the restore
    changes the attributes that differ one at a time, from what the file
    has, and names those refused: hidden and archive still come back
    beside an immutable a non-root restore can't set, and archive is
    cleared where av_modified can't be.  The view of a file that can't be
    opened (`EACCES`: root too, with av_quarantined) is reached through
    its attribute directory alone, as `ls -/` and `chmod S` reach it
    (libc's `__openattrdirat`, which `getattrat(3C)` uses), at backup and
    restore.
  - `illumos.xattr_meta`: the owner, group, mode, times and ACL of each of
    a file's extended attributes (attribute files, `runat(1)`), by name:
    `{"note":{"uid":1500,"gid":1501,"mode":416,"mtime":"2001-09-09T01:46:40.123456789Z","atime":"2001-09-09T01:46:40Z","acl":[...]}}`,
    the times in the form of the node's, `"acl"` only when it is kept, as
    `illumos.acl` is, in that form, SIDs included.  Written
    for every file with extended attributes, before their values are read:
    that read moves each attribute's atime (illumos has no `O_NOATIME`), so
    the next backup keeps the time of this one's read, and a file with
    extended attributes gets a new node in each snapshot.
  - `illumos.zfs_project`: a file's ZFS project ID and whether it hands it
    down (`zfs project -p 77 -s`), as `{"id":77,"inherit":true}`
    (`"inherit"` left out when false), when it has either; regular files
    and directories.
  - `freebsd.zfs_project`: the same on FreeBSD's ZFS (`zfs project`;
    regular files and directories on ZFS, by statfs's `f_fstypename`), in
    the same form.  OpenZFS takes Linux's `struct fsxattr` (28 bytes) there,
    with ioctls `'X'` 31 and 32 (`0x401c581f`, `0x801c5820`, as `truss(1)`
    shows `zfs project` calling them on FreeBSD 15.1); only inheritance
    (`0x20000000`) of its flags is used.  Project quotas
    (`projectquota@N`) count by it.
  - `illumos.unread_size`: on a regular file whose contents weren't backed
    up, because av_quarantined kept it closed (below), the size it had
    then, in bytes, as a number (`1234`); the node itself has size 0 and no
    content.
  - `openbsd.file_flags`: OpenBSD's `chflags(1)` flags.
  - `netbsd.file_flags`: NetBSD's `chflags(1)` flags, but those the kernel
    manages (`SF_SNAPSHOT`, `SF_SNAPINVAL`, and `SF_LOG`, which marks the
    log's inode: `chflags(2)` takes it, so it must not come back).
  - `netbsd.acl_access`, `netbsd.acl_default`, `netbsd.acl_nfs4`,
    `netbsd.system_extattrs`: as the FreeBSD ones, in the same form, read
    and set by the same code (NetBSD has FreeBSD's ACL interface under
    other system call numbers and `pathconf` names), and on symlinks too.
    They exist only on FFSv2ea (`newfs -O 2ea`, mounted `posix1eacls` or
    `nfs4acls`); plain FFSv2 has neither ACLs nor extended attributes.
  - `dragonfly.file_flags`: DragonFly's `chflags(1)` flags, all of them
    (`noscache`, `nohistory` and the rest; DragonFly has no ACLs or
    extended attributes).
  - `linux.project_id`: a file's project ID (`chattr -p`), when it isn't 0.
    bcachefs (Linux 6.12) gives in `FS_IOC_FSGETXATTR` the ID a file had
    when its inode was read in, 0 for one set since (`chattr -p`, a
    restore) until it is read in again, and the ID it has in the extended
    attribute `bcachefs_effective.project`: on bcachefs (statfs's `f_type`
    `0xca451a4e`) that is read instead, where there is one, at backup and
    by a restore to see whether the file has the ID already, as in
    rustic-bko.  The restore sets it with `FS_IOC_FSSETXATTR`, as anywhere
    (setting the attribute does nothing); the attribute itself isn't kept
    (below).  On bcachefs a directory gets its project ID, with its own
    options, as soon as the restore creates it (S6), and its entries
    inherit it then; the restore gives no file an ID it has already, so an
    entry that inherited its ID in the original comes back inheriting it,
    with no `bcachefs.project` of its own, and there a node without
    `linux.project_id` in a snapshot from BackOtter gets 0 where the file
    inherited another; in another snapshot it keeps the inherited one.
    Elsewhere a node without one leaves the file's ID as it is.  Accepted difference
    (both tools): a bcachefs file given its directory's project ID by hand
    comes back inheriting it.
  - `linux.zfs_dos_flags`: the DOS flags OpenZFS keeps on Linux
    (`ZFS_IOC_GETDOSFLAGS`), as a number: readonly, hidden, system,
    archive, nounlink, offline and sparse (mask `0x302f00000000`).
    Immutable, append-only and nodump are in `linux.inode_flags` already;
    reparse can't be set on Linux.  Only on ZFS (statfs's `f_type`
    `0x2fc12fc1`; the ioctl numbers may mean something else to another
    file system), for regular files and directories, and only when they
    aren't archive alone, which ZFS gives every file it creates or writes
    to; archive cleared is kept, as 0.  FreeBSD (`freebsd.file_flags`) and
    illumos (`illumos.system_attributes`) hold the same flags already.
  - `linux.fat_attrs`: the attributes of a file on FAT (vfat, msdos:
    statfs's `f_type` `0x4d44`; `FAT_IOCTL_GET_ATTRIBUTES`, `0x80047210`),
    as a number: read-only (`0x01`), hidden (`0x02`), system (`0x04`) and
    archive (`0x20`); volume label and directory can't be set.  Regular
    files and directories, only when they aren't what Linux gives a new one
    and the restore would give it anyway: archive alone for a regular file,
    read-only or not (its mode's write bits say that), none for a
    directory (whose read-only the mode doesn't show).  Archive cleared is
    kept, as 0.  FreeBSD keeps FAT's attributes in `freebsd.file_flags`
    (msdosfs maps them to `uarch`, `uhidden`, `usystem`, `urdonly`).
  - `linux.xfs_options`: a file's options on XFS (statfs's `f_type`
    `0x58465342`; `FS_IOC_FSGETXATTR`) that `linux.inode_flags` and
    `linux.project_id` don't carry, as
    `{"cowextsize":2097152,"extsize":1048576,"xflags":67584}`: of
    `fsx_xflags`, realtime inheritance (`t`, `0x100`, directories only),
    nosymlinks (`n`, `0x400`), the extent size hint (`e`, `0x800`), its
    inheritance (`E`, `0x1000`), nodefrag (`f`, `0x2000`), filestream
    (`S`, `0x4000`) and the copy-on-write extent size hint (`C`,
    `0x10000`), with the hints' sizes in bytes, each left out when 0 (XFS
    gives a size only with its flag).  Regular files and directories that
    have any of them.  Realtime inheritance is only a directory's (XFS
    gives a regular file none), and a directory takes it without a realtime
    device; not realtime (`r`, `0x1`), which only a regular file on a
    realtime device has, nor DAX; nor preallocated (`p`), which a dense
    restore gives every file it preallocates (S5), and a sparse one none:
    an accepted difference, in both tools, as the blocks themselves are.
  - `unix.sparse`: `true` on a regular file that had holes.
  - `unix.birthtime`: a file's birth (creation) time, on FreeBSD and NetBSD
    (`st_birthtim`, every type of file) and illumos (ZFS's `crtime`,
    regular files and directories), as a string in the form of the node's
    mtime: RFC 3339 in UTC with every nanosecond, such as
    `"2001-09-09T01:46:40.123456789Z"` or `"2001-09-09T01:46:40Z"`; any
    offset is read.  Not when the file system reports second 0 or -1 (UFS1,
    FFSv1).  Not on Linux, which can't set one, nor OpenBSD or DragonFly,
    which keep none.
  A file only gets an attribute when it has something the mode doesn't say
  (flags, an ACL not the mode's, a project ID, holes), so trees of ordinary
  files are what stock restic writes, except that files with holes carry
  `unix.sparse`, and on FreeBSD, NetBSD and illumos every file its birth
  time (and atimes are real with `--with-atime`, as in stock restic).  On
  other systems, without `--with-atime` and with no holes, they are what
  stock restic writes
  with `RESTIC_FEATURES=device-id-for-hardlinks=true` (by default it
  stores a device ID on every node: see below), save that extended
  attributes come in the order of their names (stock restic keeps the
  order the system lists them in) and a node without a link count (a FIFO)
  has no device ID.
- On restore, ACLs are set after the mode, which rewrites NFSv4 ACLs, and
  flags after everything else (contents, hard links, ownership, xattrs,
  timestamps, mode, ACLs), once per hard-linked file, since an immutable or
  append-only file refuses most of those.  ZFS DOS flags go on just before
  the inode flags: a readonly file refuses writes, a nounlink one renames,
  and any write sets archive again.  `ZFS_IOC_SETDOSFLAGS` replaces the
  whole mask, so restic reads the file's flags and changes only the kept
  ones, leaving immutable, append-only and nodump to the inode flags; an
  owner may set every kept one.  Restored onto another file system than
  ZFS, they get one warning per restore, with the number of files.  FAT
  attributes (`linux.fat_attrs`) go on there too, for the same reason (a
  write sets archive), with `FAT_IOCTL_SET_ATTRIBUTES`, which also sets the
  mode's write bits from read-only, as a `chmod(2)` would: restic reads the
  file's attributes and changes the kept ones only where they differ.  A
  FAT file system's root directory takes none (`EINVAL`).  Restored onto
  another file system than FAT, they get one warning per restore ("not
  FAT"), with the number of files.  So do XFS options (`linux.xfs_options`):
  a directory's go on in that last pass, so the entries the restore makes
  in it inherit nothing (each has its own node); one that was there (an
  earlier restore's), the target itself too, loses its options before the
  first entry the restore makes, removes or renames in it, and gets back in the last pass its node's, or those it had where
  its node has none (the target, which keeps its own metadata, those it
  had).  One the last pass doesn't get to (the restore stops early: an
  error that stops it, cancelled) gets back those it had,
  which a node without options can't give.  A
  regular file's go on also as soon as the restore creates it, while it is
  empty, since XFS takes an extent size hint on no file with data
  (`EINVAL`), and again in the last pass, which leaves options that are
  right alone.  A file the
  restore writes over (one that was there, with data) can't get a new
  extent size hint: that is a warning (S10).  A directory XFS refuses
  realtime inheritance along with an extent size hint's inheritance
  (`EINVAL`: a hint that isn't a multiple of the target's realtime extent
  size) gets the rest, and realtime inheritance alone is a warning
  (`linux.xfs_options 0x100`, S10).  A snapshot from before restic
  0.19.1+backotter.6 or rustic_core 0.13.0+backotter.9 has no realtime
  inheritance: restored over a directory that has it, a node with XFS
  options takes it off (they say it had none), one without leaves it: an
  accepted difference, in both tools.  Restored onto another file system
  than XFS, they get one warning per restore ("not XFS"), with the number
  of files.
  btrfs's no-copy-on-write flag goes on while a new file is still empty:
  btrfs ignores it on one with data.  Where the target file system doesn't support a flag, the
  others are still set and restic warns about that one (S10 below).  Where
  it doesn't support extended attributes (NetBSD's FFSv1 and plain FFSv2),
  or an attribute's namespace (`ENOTSUP`, `EOPNOTSUPP`), restic warns once
  per file, naming each attribute not set, those of FreeBSD's and NetBSD's
  system namespace (`system.NAME`) in a warning of their own, and the
  restore still exits 0; stock restic says nothing.  Where it doesn't
  support ACLs (`EOPNOTSUPP` on FreeBSD and NetBSD), restic warns once per
  file, naming each ACL not set, and the restore still exits 0, as in
  rustic-bko; without a POSIX.1e ACL, it narrows the group bits to the
  owning group's own access, so a file never comes back more open.
- Birth times are restored just before the atime and mtime.  illumos sets
  any `crtime` through the file's `SUNWattr_rw` view, with a packed nvlist
  of `crtime` alone, before the system attributes (an immutable file
  refuses it).  FreeBSD and NetBSD have no call that sets one, but their
  kernels lower the birth time to any mtime set earlier than it (UFS2,
  FFSv2, ZFS; files, directories and symlinks; owners too).  So a birth
  time earlier than the mtime is set as the mtime first, with
  `utimensat(2)` and the atime omitted, then the real times, which leave
  it; one that isn't earlier comes back as the mtime, the closest those
  systems can get.  Elsewhere the attribute is skipped quietly.  Failures
  are reported as the times' are.
- A restored symlink keeps its own times on every Unix that can set them
  (`utimensat(2)` with `AT_SYMLINK_NOFOLLOW`, as on Linux), and on FreeBSD,
  OpenBSD, NetBSD and DragonFly its permissions (`fchmodat(2)` with
  `AT_SYMLINK_NOFOLLOW`; a file system that refuses that is left alone);
  stock restic gives it the time of the restore and 0755.
- A node has a device ID (`device_id`) only where a restore needs one, to
  make hard links: a file, symlink or device with more than one link; not a
  directory, a file with one link, or a FIFO or socket, whose link count
  isn't stored.  That is restic's `device-id-for-hardlinks` feature, turned
  on by default here (beta; `RESTIC_FEATURES=device-id-for-hardlinks=false`
  turns it off), with `Links < 2` for `Links == 1`, so that a FIFO has none
  either.  It is rustic-bko's default rule (`--set-devid hardlink`), so the
  two tools' snapshots of one tree have the same nodes (not the same tree
  IDs: below).  Stock restic stores the device ID on every node:
  it changes when the same files are seen through another device (a btrfs
  subvolume or snapshot, an LVM snapshot, the disk a rescue restored to),
  which changes every node, and so every tree, of the next backup.  Restores
  use it as before, only for nodes with more than one link, so older
  snapshots, with a device ID on every node, restore as they did; the first
  backup after the change stores each directory's tree once more.
- On illumos, extended attributes (named attribute files, `runat(1)`) are
  backed up and restored, through `openat(2)` with `O_XATTR`: stock restic's
  calls for them fail there with ENOTSUP, which it ignores.  The system
  attribute views `SUNWattr_ro` and `SUNWattr_rw` are left out.  A restore
  creates an attribute file with mode 0600, so that it is never readable by
  others before it gets its own owner, mode, ACL and times
  (`illumos.xattr_meta`), with `fchownat(2)`, `fchmodat(2)`, `facl(2)` and
  `utimensat(2)` on the attribute directory, in that order, once the values
  are written; an attribute the restore left out is left alone.  This goes
  before the file's own times (writing an attribute file leaves them) and
  flags.  A snapshot without the attribute restores as before.
- A file with illumos' `av_quarantined` system attribute can't be opened
  for reading, by root either (`EACCES`), nor can its attribute directory
  through it; stat, the system attributes (above) and the ACL still can.
  So when opening a regular file for its contents fails with `EACCES` and
  its system attributes have av_quarantined, the backup keeps its node
  without them: mode, owner, times, links, inode, device, SID owners, ACL,
  `illumos.system_attributes` (av_quarantined set) and creation time as
  for any file, no content, size 0, and `illumos.unread_size` with its
  real size.  Its extended attributes and `illumos.xattr_meta` can't be
  read (`EACCES`) and are left out, and so is its ZFS project (read through
  a descriptor of the file).  The backup warns once for the file,
  "PATH: av_quarantined: contents not backed up (N bytes)", and still
  exits 0 (an `fs.BackupWarning`); the attribute is never touched.  Any
  other failure to open a file is an error as before.  A file whose node
  has `illumos.unread_size` is never taken as unchanged from a parent
  snapshot: the next backup tries its contents again.  A restore creates
  such a file empty, a new one in place of any file there that isn't empty
  already (that may be quarantined, and can't be read or have its extended
  attributes listed), restores everything else as for any file, the system
  attributes last as always, so that it ends quarantined again, and warns
  once for it, "PATH: contents were not backed up (av_quarantined at
  backup, N bytes)"; that is not an error.  On another OS it is the same
  empty file and warning.  Older restic and stock restic warn once about
  the unknown attribute and restore the empty file.
- illumos ZFS project IDs are restored with the extended attributes'
  metadata, before the flags, as each node's own ID and inheritance,
  whatever a file got from the directory it was created in; on another file
  system than ZFS (`ENOTTY`) they are a warning (S10).  ZFS on illumos has no
  `FS_IOC_FSGETXATTR`, but ioctls `'X'` 31 and 32 with an 8-byte struct of
  the flags, of which only inheritance (`0x20000000`) is used, and the
  project ID (checked on OmniOS r151058, with `truss` and `zfs project`).
- FreeBSD ZFS project IDs (`freebsd.zfs_project`) are restored with the
  system extended attributes, before the flags, as each node's own ID and
  inheritance, as on illumos; on UFS (`ENOTTY`) they are a warning (S10).
- **Restoring over flags that refuse it.**  Before the restore touches a
  file or directory it finds at a node's path (to rewrite it, give it its
  metadata, replace it, link over it, or put entries in it), it clears the
  flags that would refuse that, keeping the others, but only where it knows
  the node's flags: the node has them, or the snapshot is from BackOtter
  (where a node without them had none).  A node without flags in another
  snapshot leaves the file's flags alone, and the restore fails for it
  ("operation not permitted"), as stock restic does.  A directory that was
  there loses them only once the restore changes it: before it makes,
  removes or renames an entry in it, or gives it its metadata.  A file
  whose name the restore removes or renames another over (replacing it,
  linking over it, `--exact` breaking its hard link; without `--exact`, one
  with other names, which the file restorer replaces by a new one) is held
  open (`O_RDONLY|O_NOFOLLOW|O_NONBLOCK`) from before its flags come off,
  and they go back on it through that descriptor once the name is gone
  (`fchflags(2)` on the BSDs, the ioctls below on Linux): its other names,
  outside the target too, keep them.  `--delete` (under `--exact` too)
  clears no flags of what it removes, as in stock restic: an entry
  protected on its own stays, with an error for it, and the directory's
  other entries the snapshot hasn't got are still removed; the directory
  (which loses its own flags for the removals, as for any change) still
  gets its metadata, and its flags in the late pass.  But a name of a file
  another name of which the restore removed or renamed over (as above),
  clearing its flags for that, loses them again: they were the restore's
  to manage.  It is removed, held open as above (one such name at a time),
  and the file's other names, outside the target too, get them back.  What
  the second pass replaces (a special file over such a file, a later name
  of a hard-linked file linked over one) is removed between the passes, so
  that `--delete` knows the file in every directory it empties, those
  before the replaced name too; under `--dry-run` nothing is.  On the BSDs
  a name that can't be held open (a hard-linked symlink) loses the flags
  by path, and with it the file's other names: that is an error, not
  silent.  A bcachefs snapshot can share its origin's device and inode
  numbers, so an unexpected name of another file there may count as such
  a name (removed past its flags; accepted).  An entry `--delete` removes
  only part of (`RemoveAll` failing below it) is reported deleted for what
  went.  The flags cleared: on FreeBSD immutable, append-only and undeletable, the owner's and
  the system's (`uchg`, `uappnd`, `uunlnk`, `schg`, `sappnd`, `sunlnk`), and
  ZFS's DOS read-only (`urdonly`), which refuses writes too; on NetBSD and
  OpenBSD `uchg`, `uappnd`, `schg`, `sappnd`; on DragonFly those and
  `uunlnk`, `sunlnk`; on Linux immutable and append-only (`i`, `a`), through
  `FS_IOC_FSSETXATTR` where the file system has it (it leaves btrfs's
  `btrfs.compression` alone), else `FS_IOC_SETFLAGS`.  The late flag pass
  then gives every file its node's flags, so a restore over an installed
  FreeBSD (whose `libc.so.7`, `ld-elf.so.1`, `init` and `su` are `schg`)
  puts back the snapshot's contents and metadata.  Files the restore leaves
  alone (`--overwrite never`, or `if-newer` with a newer file) keep their
  flags.  There is no option to clear flags in other cases: BackOtter's
  restores over an existing tree clear them first themselves.  Clearing a system flag takes root at securelevel 0 or below (a
  rescue system's is -1); where it is refused, what the restore does next
  fails as before, with the error.  Before this, such a file kept its
  changed contents and the restore exited 1 ("operation not permitted").
  illumos' immutable, appendonly and nounlink system attributes are not
  cleared yet: a restore over such a file there still fails for it, in both
  tools.  rustic-bko does the same.
- **SIDs on illumos.**  A file owned by a SID (a Windows user or group, as
  the SMB server and ZFS keep them) has an ephemeral uid or gid, which
  idmapd hands out when asked and forgets at a reboot: restored as a number
  after a reboot, it becomes another SID's or nobody (60001).  So backup asks
  libidmap for the SID of every ephemeral owner, group and ACL entry and
  keeps it, and restore asks it for the id the SID has now, and gives the
  file that (a second `lchown(2)`, after the one with the numbers) and the
  ACL entry that.  A SID idmap can't map gets nobody (60001), never the
  number the backup saw, which may be another SID's by now, with a warning
  once per attribute and the number of files at the end; that is not an
  error.  A backup where idmap gives no SID warns once
  (`Warning: <file>: idmap offline: SID owners not kept: ...`), keeps the
  numbers alone, and still succeeds (exit 0), as rustic-bko does; with
  idmapd not running at all, `stat(2)` already gives every ephemeral id
  as 60001, and nothing can be kept.  So **svc:/system/idmap must be
  online** at backup and at restore: BackOtter's illumos rescue system
  should run `svcadm enable -s idmap`.
- **libidmap on illumos.**  restic is built without cgo; it calls libidmap
  as it calls libc, through `//go:cgo_import_dynamic` and the runtime's
  `sysvicall6`.  So the illumos binary links `libidmap.so.1` at load time:
  the run-time linker loads it when restic starts, and restic won't start
  without it.  That is no limit in practice: every illumos system has it
  in `/usr/lib` (`/usr/lib/64` for 64-bit), as part of its core
  (`system/library`), whether idmapd runs or not.  (rustic-bko opens it
  with `dlopen(3)` when first needed instead.)  The imports' names start
  with `libc_` whatever their library: only for those does the Go
  assembler address them absolutely, as dynamic imports must be on
  illumos (`useAbs` in `cmd/internal/obj/x86`).
- Restoring `ID:subfolder` gives the target directory the subfolder's own
  metadata (owner, mode, times, extended attributes, ACLs, flags), as it
  does everything below it, when the restore creates the target or finds it
  fresh: a new file system's root, BackOtter's case.  The target is fresh
  when it holds nothing but what file systems are made with and other
  file systems mounted below it: every entry walking it finds (never
  following symbolic links) is one of
  - an entry a file system is made with, in any directory: a
    `lost+found` directory (ext2/3/4's mkfs, bcachefs format, illumos
    UFS's newfs) and FreeBSD UFS's `.snap` directory (newfs), whatever
    they hold; FreeBSD UFS's `.sujournal` regular file (newfs -j), of any
    size; and nilfs2's `.nilfs`, an empty regular file (size 0), which
    mkfs.nilfs2 2.0.0 to 2.2.9 make (Ubuntu 24.04, Zorin 18; 2.2.10 and
    later make none).  vfat (Linux's mkfs.fat, and the BSDs'
    newfs_msdos, whose volume label entry is never listed), jfs, f2fs,
    xfs, btrfs, ZFS, NetBSD, OpenBSD and DragonFly UFS, HAMMER2 and
    Haiku's BFS (rustic-bko only) make none.  Not on the list, so not
    fresh: a new nilfs2 made by mkfs.nilfs2 before 2.0.22 (2010), whose
    root also holds an empty regular file `.sketch`, and a ZFS dataset
    with `snapdir=visible`, whose root lists its `.zfs` directory (with
    the default, `snapdir=hidden`, it lists nothing);
  - a mount point: a directory whose device (`st_dev`) differs from its
    parent's, walked into with the same rule.  On Linux every btrfs
    subvolume (mounted or not) and every ZFS dataset has a device of its
    own, as every mounted file system has elsewhere;
  - a directory on the path to a mount point: one that holds, at some
    depth, only such entries and at least one mount point (`var/` and
    `var/lib/` above a `var/lib/portables` subvolume).

  With `restore --exact` or `--target-metadata` the target gets it
  whatever it holds.
  So a bare-metal restore's root still gets the node's metadata with the
  other new file systems mounted below it (`/boot`, `/boot/efi`, `/home`,
  ZFS datasets, btrfs subvolumes).  A plain directory on the target's own
  file system that leads to no mount point, even an empty one, makes it
  not fresh: a freshly booted system's `/tmp`, holding only empty
  `.X11-unix`, `.ICE-unix` and `systemd-private-*/tmp` directories, keeps
  its sticky bit, owner, xattrs and ACLs.  An empty target is fresh; one
  with more than 4096 directories is not.  A shared target, one with the
  sticky bit or write permission for others (`S_ISVTX`, `S_IWOTH`), is
  never fresh, empty or not: an empty `/tmp` (in a container, on a minimal
  system, a new tmpfs) or `/dev/shm` keeps its mode 1777, owner, xattrs
  and ACLs.  mkfs, newfs, `zfs create` and `btrfs subvolume create` never
  make such a root.  (Not on Windows, whose permission bits Go makes up.)
  rustic-bko follows the same rule.
  Stock restic leaves the target as it was, so a restored file system's
  root kept mkfs's mode and had no SELinux label.  A target with anything
  else anywhere below it (a file, a symbolic link: `/tmp`, `/srv`) is left
  exactly as stock restic leaves it: no chown, chmod, times, xattr or ACL
  change, no flag change.
- Access times, holes, Linux project IDs and casefolding follow the rules
  below, which rustic-bko follows too, so that either tool restores the
  other's snapshots the same way.
- Extended attributes are stored in the byte order of their names, on
  every system restic reads them on but Windows (Linux, macOS, FreeBSD,
  NetBSD, illumos), as rustic-bko stores them, so that the two tools'
  nodes are the same; stock restic keeps the order the file system lists
  them in.  The order means nothing to a
  restore, which sets each attribute by name.
- bcachefs' `bcachefs_effective.*` extended attributes are neither backed
  up nor restored (nor removed from a restored file), as in rustic-bko:
  they show the options a file has, its own (`bcachefs.*`, which are kept)
  or inherited from its directory, and its project ID (`linux.project_id`,
  read from `bcachefs_effective.project`), and setting one succeeds but
  does nothing.  Nor is `bcachefs.project`, which bcachefs 1.39 (not Linux
  6.12's) lists for a file given a project ID rather than inheriting it:
  `linux.project_id` carries the ID, and bcachefs refuses to have the
  attribute set to anything but 0 (`EINVAL`), so a restore of a snapshot
  that holds it (from an earlier build) skips it.  Stock restic keeps them
  all.
- Times in nodes (and `unix.birthtime`, `illumos.xattr_meta`) are written
  in UTC with `Z`, as stock restic writes them; stock rustic writes the
  same instants with `+00:00`.  Both tools read either form (any offset),
  so the two differ only in a snapshot's bytes, never in what a restore
  sets.
- Accepted difference (both tools): the two tools' snapshots of one tree
  have the same nodes but not the same trees' bytes, so not the same tree
  IDs, even in one repository.  restic writes a symlink's `linktarget` and
  `linktarget_raw`, and a device's `device`, after `links`, in its `Node`
  struct's order; rustic writes them right after `type` (serde's `flatten`
  of its node type).  And restic escapes `<`, `>` and `&` in names and
  other strings (`\u003c`, Go's `json.Marshal`), which rustic doesn't.  So
  a directory holding a symlink, a device or such a name gets a different
  tree in each tool, and so does every directory above it, the root
  included.  The files' data blobs, and the trees that hold none of these,
  are shared between the tools.  Either tool restores the other's
  snapshots; BackOtter's checks compare the two tools' snapshots node by
  node, never by tree ID.
- A node without an mtime gets no times at restore: the file keeps the
  times the restore gave it.  A node without an atime gets its mtime as
  its atime.  Stock rustic wrote such nodes for the directories above the
  backed-up path (`/home` in a backup of `/home/m`), and rustic-bko still
  writes them where a directory above the snapshot's path isn't one on
  disk (`--as-path`, stdin; its BACKOTTER.md); stock restic set the zero
  time, whose Unix time in nanoseconds Go leaves undefined, which
  DragonFly refuses (`EINVAL`, so a whole-snapshot restore exited 1) and
  other systems set as some date centuries ago.  The birth time, if the
  node has one, is still set.
- The directories above the backed-up path are stored with their own
  metadata (their `lstat`), as stock restic stores them, and rustic-bko
  stores them the same way (stock rustic made nodes of its own: mode
  `0755`, no owner or times), so that the two tools' snapshots are the
  same and a whole-snapshot restore gives those directories their own
  mode, owner and times in either tool.
- A device node whose device number is 0 (`/dev/console` on NetBSD and
  OpenBSD, `mknod c 0 0`) has no `device` field (Go's `omitempty`), as in
  stock restic; rustic-bko leaves it out too (stock rustic wrote
  `"device":0`).  A node without one is device 0 to either tool.
- Likewise a regular file whose mode is 0 (permissions `0000`, such as
  `/etc/shadow` on Red Hat's and SUSE's systems) has no `mode` field, as in
  stock restic; rustic-bko leaves it out too (stock rustic wrote
  `"mode":0`), and either tool restores a regular file without one with
  permissions `0000`.
- A restore never removes a file's SELinux label (`security.selinux`)
  where its node has none: the system gives every new file one, and SELinux
  lets nobody remove it (`EACCES`, root too), so stock restic failed (exit
  1) on every file of a snapshot from a system without SELinux, on the
  root of a btrfs subvolume (which has none) and on the directories above
  the backed-up path of a stock rustic snapshot, restored onto Rocky or
  openSUSE.  The file keeps the label the restore gave it.  A node with a
  label sets it, as before.  The same in rustic-bko.
- Restores over existing files clear immutable and append-only first
  (`fs.ClearRestrictingFlags`, where the node's flags are known: above), through `FS_IOC_FSSETXATTR`, then
  through `FS_IOC_SETFLAGS` where that left either set: on Ubuntu 24.04's
  OpenZFS (2.2) `FS_IOC_FSSETXATTR` cleared immutable but left append-only,
  as if it read `fsx_xflags` as `FS_IOC_GETFLAGS`'s flags (where
  `FS_XFLAG_APPEND` is immutable), and a restore over an append-only file
  on ZFS failed (exit 1); OpenZFS 2.3.9 clears both.  The same in
  rustic-bko.
- illumos doors (`S_IFDOOR`: `/etc/sysevent`, `/var/run`, `/etc/svc/volatile`)
  are skipped at backup, quietly, as sockets are: a door is a running
  program's door server, made again when it starts, and a restored one
  would have nobody behind it.  Stock restic failed on each (`unsupported
  file type "irregular"`, exit 3).  rustic-bko skips them too.
- On illumos tmpfs, which has a `SUNWattr_rw` view but refuses a `crtime`
  in it (`EINVAL`), a restore sets no birth time and says nothing, as on
  UFS, which has no view (debug log only); it had been an error per file
  and directory (exit 1).  The same in rustic-bko.
- On a file system without NFSv4 ACLs (illumos tmpfs and UFS, which have
  only POSIX-draft ones and refuse `ACE_SETACL` with `ENOSYS`; `ENOTSUP`
  and `EOPNOTSUPP` too), an `illumos.acl`, or the ACL of an extended
  attribute in `illumos.xattr_meta`, that can't be set is a warning per
  file, naming it (S10): the file keeps the mode restored before it, which
  ZFS made from the ACL, and the restore exits 0.  It had been an error
  per file (exit 1), while rustic-bko warned and exited 0.  `EINVAL` (an
  ACL ZFS won't take) stays an error.
- A restore over a hard-linked file whose contents changed (a line
  appended to one of its names, say) rewrites it whole.  restic replaces a
  file with other links by a new one before writing it, but kept the
  blobs that still matched out of the new file: the whole group came back
  with NULs where they were, or empty (when only its size was wrong), with
  no error.  Stock restic had the same bug until 0.20.0 (c4f9e5060,
  #22086, which this branch now takes instead of its own fix); rustic-bko
  was right.
- **`restore --exact`, `--clone-from PATH=DIR`, `--target-metadata`**,
  restore-side only, as rustic-bko's (0.11.4+backotter.11, rustic_core
  `commands/restore/exact.rs`), for bko-holt load's shared btrfs snapshots
  (backotter `docs/design/btrfs-snapshots.md`).  `--exact` makes a target
  that is there already exactly the snapshot, writing only what differs:
  - it implies `--delete` and `--overwrite always` (another `--overwrite`
    is refused), so every existing file is read and compared blob by blob
    (rustic-bko: `--verify-existing`), and a file of the same size and
    mtime with other contents is fixed;
  - an existing regular file with more than one link is first replaced by
    a reflink clone of itself (`FICLONE` into a new temporary file in its
    directory, `.bko-exact-` and random digits, made `O_EXCL`, renamed
    over it), or removed where the file system can't clone, so no write
    or metadata change reaches its other names; the second pass then
    makes the snapshot's links.  Not a hard-link group whose names in the
    target are already exactly the snapshot's and whose contents match:
    one file, with a link for each name the restore has for it and no
    more (none outside the target).  It stays, inode and all.  A file
    whose link can't be broken is an error (exit 1) and is left as it is,
    contents, holes, metadata and flags (the restricting flags that came
    off for the break go back on), and the snapshot's other names for it
    aren't linked to it (an error each).  A clone that fails and can't
    remove its temporary file leaves the file as it is too, with an error
    naming the temporary file;
  - an entry whose metadata already matches is left untouched: what a
    backup with real atimes would record for it now (`ToNode`) is its node,
    but for what a restore doesn't set (change time, inode, device, link
    count, owner names, contents, holes: `unix.sparse`) and the owner's
    IDs when not root; with `--ownership-by-name` as root nothing matches.
    A generic attribute the node lacks counts only in a snapshot from
    BackOtter (where it was none); in another it is unknown, and left as
    the file has it, as is an illumos ACL an older BackOtter left out
    (`illumos.acl`, above).  A birth time counts only where both have one:
    FreeBSD and NetBSD record one for every file, which a node from
    elsewhere lacks, and since they can only lower a birth time (above),
    one at or before both the node's and its mtime is what a restore would
    leave.  So an exact restore over a matching tree moves no ctime,
    hard-linked files' included, nor its restricting flags;
  - but on a mount with atimes where there is no `O_NOATIME` (the BSDs:
    UFS, NetBSD's FFS as installed; FreeBSD installs ZFS `atime=off`), the
    restore's own reads move atimes: each file's when its contents are
    compared, each directory's when it is listed (`--delete`), a
    symlink's when it is read.  The restore sets them back, which moves
    their ctimes.  Mount such a target `noatime` to keep them (Linux reads
    with `O_NOATIME`, which root and the owner have);
  - a symlink to the same target, a FIFO and the same device stay;
  - a restricting flag comes off only for what the restore changes (as
    for every restore over a file, above): before a file is written, its
    link broken, its holes filled or its metadata set, before a special
    file is replaced or given metadata (a kept symlink's `uchg` on the
    BSDs), and before an entry is made, removed or renamed in a
    directory, or the directory's metadata set, so an immutable directory
    whose entries and metadata match keeps it, and its ctime; one the snapshot's other names will be
    linked to loses it at once.  It goes back with the late flags if the
    node has it, and on the old file, which the names outside the target
    keep, as soon as the link is broken (above);
  - an SELinux label the node lacks is removed (only under `--exact`); a
    removal that fails but for a file system without extended attributes
    (`ENOTSUP`) or a file without the label (`ENODATA`) is an error
    (S10).  Wherever SELinux is active, permissive too, the kernel refuses
    to remove a label (`EACCES`), root's too, so a snapshot without labels
    would give one error per file: those refusals are one error for the
    whole restore, at the first file, with their count (`SELinux labels
    the snapshot hasn't got not removed: N files in all, the first: ...`),
    and the restore exits 1; any other failure, `EPERM` too, is the file's
    error;
  - the target gets the subfolder's own metadata, whatever it holds.

  `--clone-from PATH=DIR` (only with `--exact`): before the restore, the
  same snapshot's tree at `PATH` (a directory) is walked, metadata only;
  each regular file there of more than 0 bytes that `DIR/relpath` holds,
  a regular file of its size, is offered by its content (blob list), the
  first in depth-first name order winning, but none at or below the
  target when that is inside `DIR`.  A file the restore would write whose
  content is offered, and that takes no flag or XFS option before its
  data (no-copy-on-write), is cloned whole and given its metadata after.
  The clone goes into a new temporary file in the file's directory, as
  above, renamed over it, so a clone that fails leaves the file as it
  was, for the restore to write what differs (sparse if it is new); one
  whose temporary file can't be removed is a warning naming it.  Before
  it is renamed the clone is read and compared with the file's blobs
  (`verifyFile`, as `--verify` does: the blobs' IDs are hashes of their
  contents, so nothing is read from the repository): what `DIR` has at the
  file's path, of its size, can be another file (one hidden below a mount
  point at the backup), or have changed since it was restored.  The clone
  is compared, not the source: nothing else writes to the clone, so what
  was compared is what stays, and reading the source could move its atime.
  One with other contents, or that can't be read, is a clone that failed,
  no error: the file is written, and one warning says how many there were.
  The files are cloned 10,000 at a time in the first pass, and the rest
  after it, as many at once as `--verify` reads.  (Up to 0.20.0+backotter.5
  a source was trusted on its size, and such a file came out with the other
  one's contents, exit 0.)  The source is opened `O_NOFOLLOW|O_NONBLOCK` and
  checked with `fstat` (S11).
  A file is never cloned onto itself.  Only Linux clones
  (`unix.IoctlFileClone`); elsewhere nothing is tried, the file is
  written, and `--exact` breaks a hard link by removing the name.  `--target-metadata` gives the target the subfolder's metadata
  even when it isn't fresh (below).  bko-holt greps `restore --help` for
  `--exact` and `--target-metadata`.

  Known limits: a kept special file with more than one link (a FIFO, a
  device) gets its metadata in place, which its other names see; a file
  whose clone had other contents isn't cloned from another that may have
  them (the first with its blobs is the one tried), but written; the guard
  against cloning from the target goes by path, so it misses a bind mount
  of the target, and `DIR` inside the target.
  Restricting flags that came off stay off when the restore stops after
  (an interrupt, a fatal error) before the late pass sets them; a re-run
  sets them.  On Linux a clear that fails after `FS_IOC_FSSETXATTR`, at
  the second `FS_IOC_GETFLAGS` or the `FS_IOC_SETFLAGS`, reports nothing
  cleared, so nothing is put back on a file left shared or the other
  names of one replaced.  A hard-linked symlink's flags on the BSDs (it
  can't be held open) are put back by path, which its other names don't
  get once that name is gone (nothing is there then: not an error).  On UFS and FFS mounted with atimes the
  BSD tests that a second `--exact` run moves no ctime compare inodes
  alone (the restore's own reads move atimes, above).

  0.19.1+backotter.8 fixed, after a review of .7: a fixed temporary name
  (`.bko-exact-NAME`, opened without `O_EXCL`) that truncated and renamed
  over the file a snapshot entry of that name in the same directory, and
  left it holding zeros, with no error; a restore that went on with a
  file whose link it couldn't break, and gave the shared file its holes
  and metadata; a clone that emptied an existing file before failing
  (every one, off Linux or without reflinks), losing the blobs that
  matched, and made a new file not sparse; a kept special file on the
  BSDs refusing its metadata for its `uchg`; a failed label removal that
  was only a warning; hard-link groups broken and made again on every
  run; clone sources opened without `O_NONBLOCK`.  rustic-bko
  (0.13.0+backotter.12) still has all but the special file's flags and
  the label (a per-file warning there, counted under `--strict-exit`).

  0.19.1+backotter.9 fixed: on FreeBSD and NetBSD every entry of a
  snapshot not from there (or a stock one) failing to match for the birth
  time a backup there records, so that a second `--exact` run rewrote
  every file's metadata (`lchown`, `utimensat`, `chmod`) and moved its
  ctime, kept hard-link groups' included; a generic attribute a stock
  snapshot's node lacks (flags, ACLs) doing the same; a node's
  `unix.sparse` doing the same where the file has none (written dense
  over an existing one); restricting flags cleared, and so set again
  with the late flags, on every file and kept special file whose
  contents and metadata matched, moving its ctime; a file whose link
  couldn't be broken losing its restricting flags for good, with its
  other names; a clone's temporary file left behind with nothing said
  (debug log only); one `security.selinux` error per file where SELinux
  is active.  And, from stock restic, a symlink in the way of a file on
  FreeBSD and DragonFly (`EMLINK` for `O_NOFOLLOW`, not `ELOOP`) and
  NetBSD (`EFTYPE`) being an error, not replaced
  (`fs.IsNotFollowed`).

  0.19.1+backotter.10 fixed: a file the restore replaced losing its
  restricting flags on its other names, outside the target too, for good:
  one whose hard link `--exact` broke, and without `--exact` one with
  other names, which the file restorer replaces, one linked over, or one
  in the way of another type of file (the flags are put back on the old
  file through a descriptor held open); so too an unexpected name of such
  a file that `--delete` then removed under `--exact`, though `--delete`
  never clears flags (it now stays, with the error); every existing
  directory losing its restricting flags (and on XFS its options) as the
  restore entered it, so that under `--exact` an immutable directory whose
  entries and metadata matched was given its metadata and flags again,
  moving its ctime each run; and an `EPERM` from removing a label folded
  into the once-per-restore SELinux error, which is `EACCES`'s alone.

  0.19.1+backotter.11 fixed, after a review of .10: `--delete` (plain or
  under `--exact`) failing on an unexpected name of a file the restore
  replaced, which had its flags back (an installed FreeBSD's `schg`
  hard-link sets, `chpass`/`chfn`/`chsh` and `passwd`/`yppasswd`, larger
  than the snapshot's): such a name is removed again, as in .9, and the
  file's other names keep the flags; `--delete` stopping at the first
  entry it couldn't remove, leaving the directory's others; and, from .9,
  such a directory then getting neither its metadata (mode, owner,
  times, ACLs, extended attributes) nor the restricting flags that came
  off for the removals.  On the BSDs a symlink with flags replaced by
  another was an error (putting the flags back by path found nothing),
  though the restore succeeded.  A failure to put back the flags of a
  file whose contents weren't backed up was reported twice.

  0.19.1+backotter.12 fixed, after a review of .11: `--delete` still
  failing on an unexpected name of such a file in a directory the second
  pass had left before it replaced another name of the file (with a
  symlink or another special file, or a hard link's later name); `--delete`
  holding every such name in an entry open at once, and on the BSDs a
  hard-linked file cleared by path losing its flags on its other names
  without an error; and an entry `--delete` removed only part of reporting
  nothing deleted.
- **`backup --add-file PATH=FILE`** (repeatable), as rustic-bko's
  (rustic_core `archiver/add_files.rs`), for BackOtter's backup off Linux,
  which can't stage its `/.bko-holt/system.json` and LUKS2 headers beside
  the system's files in a private mount namespace
  (`internal/archiver/add_files.go`).  It puts the regular file FILE, read
  from outside the backup's targets, at PATH in the snapshot; nothing is
  mounted or written:
  - PATH (split at the first `=`) is absolute, with no empty, `.` or `..`
    part, and strictly below one of the targets (the deepest wins; a
    relative target is made absolute, as the archiver names it).  A PATH
    given twice, or below another PATH, is refused.
  - FILE must be a regular file by `lstat`, and again once opened
    (`O_NOFOLLOW`); its node is `NodeFromFileInfo`'s, as any file's (mode,
    owner, times, extended attributes, BackOtter's attributes), named
    PATH's last part.
  - The directories on PATH's way the backup hasn't are made: mode
    `os.ModeDir|0700`, the uid, gid, user and group of the first FILE
    below them (by PATH, compared part by part, as rustic-bko's
    `Path::cmp`: `/x/a/g` before `/x/a-b/f`), and its mtime as their
    mtime, atime and ctime.
    A directory the backup has keeps its own node.
  - `saveDir` and `saveTree` merge the added names into their sorted
    lists, so trees stay ordered.  A PATH the backup has, or one with a
    non-directory of the backup on its way, fails the backup before a
    snapshot is saved; an entry an exclude or an ignored read error left
    out is no conflict.
  - An added file is never taken from the parent snapshot: it is read
    every backup and counted as new.
  - An added file that can't be read when it is saved (opened or read)
    fails the backup, no snapshot saved, though the backup command's
    error handler only warns about a file of the backup's own: the tree
    saver's handler (`treeSaverError`) knows the FILEs.  The first
    `--add-file` error is the one the backup ends with, not the "context
    canceled" of what it stopped.
  - Refused with `--stdin` and `--stdin-from-command`, and on Windows.
  Tests: `internal/archiver/add_files_test.go`.  Since
  0.20.0+backotter.2.
- The version reads `X.Y.Z+backotter.N`, so `restic version` and every
  snapshot's program version say which build made it.

## Rules shared with rustic-bko

rustic-bko's BACKOTTER.md states the same rules, in the same words where it
can.  S1 to S11 are their numbers in BackOtter's plan; S12 is BackOtter's
own addition, made after that plan with the sparse-file work (batch 3).

- **S1 Access times.**  Backup stores each file's and directory's real atime
  with `--with-atime` (BackOtter passes it); by default it stores the mtime
  in its place, as stock restic does (`--with-atime=false` too; the `=` is
  needed: `--with-atime false` backs up a path named "false").
  rustic-bko's switch is `--set-atime yes`; its default, as stock rustic's,
  is `--set-atime mtime`.  Neither tool changes the source's atimes where it
  can help it: on Linux every file
  opened for reading and every directory opened for listing gets
  `O_NOATIME`, retried without it on `EPERM` (neither its owner nor root).
  Symlinks can't be spared: Linux's `readlink(2)` updates a symlink's atime
  as any read does (always on `strictatime`), and has no `O_NOATIME`, so a
  backup with either tool moves the atimes of the source's symlinks.  The
  snapshot still has the old ones (the `lstat` comes before the
  `readlink`), and a restore gives them back.
  Other systems have no `O_NOATIME`, and there listing a directory moves its
  atime (where the file system keeps them: not read-only, `noatime` or
  ZFS's `atime=off`; reading a file moves its own).  So both tools take a
  directory's `lstat` before they list it, the backup's root included
  (restic's archiver always did; rustic-bko's walker now keeps the metadata
  it takes before it reads a directory), and with real atimes stored
  neither runs its size scan there (as with `--no-scan`; restic's scanner
  and rustic-bko's run beside the backup, listing directories before the
  backup reaches them, which gave the snapshot the scan's time as their
  atimes).  Progress then shows no total or ETA.  With the default (the
  mtime in the atime's place) the scan runs on every system, as in stock.  Files' atimes are those before the backup read them.
  Linux, with `O_NOATIME`, keeps its scan.  `rewrite` keeps the stored
  atimes, in both tools.  `restore --verify` reads
  the restored files with `O_NOATIME`, so it doesn't undo their atimes.
- **S2 Ownership.**  Each tool keeps its stock default: restic restores
  files' numeric uid and gid, and `--ownership-by-name` gives them the IDs
  their user and group names have on the target instead; rustic-bko, as
  stock rustic, maps names by default, and `--numeric-id` gives the numeric
  IDs (BackOtter passes it).  A name that is empty or unknown there falls
  back to the saved ID, never to 0 (in restic since 0.20.0 upstream's own
  rule, 5cda063cb, #22185, with a warning per name).  A restore not running as root ignores the
  ownership it can't set (`EPERM`, `EACCES`), as stock restic does, and so
  does rustic-bko, which warned about each file (the root-owned directories
  above the restored path, say); any other metadata it isn't permitted to set (`EPERM`, `EACCES`:
  `trusted.*` extended attributes, FreeBSD's system extended attributes,
  a project ID, ...) gets one warning per file, naming what wasn't set,
  and isn't an error.  The late file and inode flags stay errors (S10).
- **S3 Which files are sparse.**  A regular file whose lstat gives `size`
  and `blocks`:
  1. is not sparse if `size <= 0`, nor, off Linux (and Android), if
     `blocks*512 >= size`.  On Linux a file with `blocks*512 >= size` is
     sparse only if `lseek(fd, 0, SEEK_HOLE)` finds a hole before `size`
     and then FIEMAP (`FS_IOC_FIEMAP` over `[0, size)`, without
     `FIEMAP_FLAG_SYNC`, page after page until `FIEMAP_EXTENT_LAST` or the
     size) finds a gap in its extents, the tail past the last extent
     included: every extent counts as allocated, whatever its flags
     (unwritten, delayed allocation, unknown, ...).  ext4 and XFS count
     their extent tree's blocks in `st_blocks`, so a file with a few holes
     can show blocks enough for its size (mx25's `locale-archive`: nine
     4 KiB holes).  A hole at or past the size, any SEEK_HOLE error (JFS
     and nilfs2 aren't probed, below), or any FIEMAP error means not
     sparse.  So a preallocated file or a swap file (unwritten extents,
     which SEEK_HOLE may report as holes, but no gap) isn't sparse, and a
     dense file never pays for FIEMAP.  On a file system without FIEMAP,
     where the answer could only be not sparse, the file isn't probed at
     all (no SEEK_HOLE, no FIEMAP): `statfs` `f_type` ZFS `0x2fc12fc1`,
     tmpfs `0x01021994`, NFS `0x6969`, FUSE `0x65735546`, ceph `0x00c36400`,
     JFS `0x3153464a` and nilfs2 `0x3434` (restic's `noFiemapFS`,
     rustic_core's twin list in `sparse.rs`; `f_type` cached per device),
     since 0.20.0+backotter.4: SEEK_HOLE on a ZFS file with dirty data waits
     for a txg sync (`zfs_dmu_offset_next_sync=1`), and NFS and FUSE pay a
     round trip per dense file.  Since 0.20.0+backotter.3 (rustic-bko:
     rustic_core's same rule); before, `blocks*512 >= size` meant not sparse
     everywhere.  Out of scope: UFS's indirect blocks hiding holes on the
     BSDs, illumos and macOS (not sparse there, as before);
  2. is sparse if the OS has no SEEK_HOLE probe: the blocks decide.  Both
     tools probe on Linux (and Android), FreeBSD, macOS and illumos, and not
     on OpenBSD, NetBSD, DragonFly, Solaris or anything else.  DragonFly has
     SEEK_HOLE, but HAMMER2 answers `EOPNOTSUPP`, and tmpfs always the file's
     size, which would miss real holes;
  3. otherwise is sparse if `lseek(fd, 0, SEEK_HOLE)` finds a hole before
     `size`.  If the probe fails with `EINVAL`, `ENOTSUP`/`EOPNOTSUPP` or
     `ENOTTY` (the file system can't answer), the blocks decide: sparse.  Any
     other error (a failed open, `ENXIO`, `EACCES`, ...) means not sparse.
     On Linux's JFS and nilfs2 (`statfs` `f_type` `0x3153464a` and
     `0x3434`), whose SEEK_HOLE is the kernel's generic one and always
     answers the size, the probe isn't made and the blocks decide too:
     neither compresses nor keeps data in the inode, so fewer blocks than the
     size mean holes;
  4. on Linux the probe uses the descriptor opened for the inode flags and
     project ID, so each file is opened once; if that open fails, the file
     is not sparse.  Elsewhere the probe opens the file with
     `O_RDONLY|O_NOFOLLOW|O_NONBLOCK|O_NOCTTY|O_CLOEXEC`.  The decision always
     uses the lstat's size and blocks.

  On DragonFly's HAMMER2 the blocks mark more than files with holes, in
  both tools alike: a file of up to 512 bytes, kept in its inode (0
  blocks), a compressed one (LZ4 by default) and runs of zeros, which
  HAMMER2 doesn't store.  That does no harm: such a file is restored sparse
  (S4), which writes every byte of it but the parts of each chunk that are
  zeros within a block, so it comes back the same, only with holes where
  those zeros were (HAMMER2 itself stores no zeros anyway).

  A sparse file gets `"unix.sparse": true`.  On restore, `false`, no
  attribute or a malformed one (S9) means "not marked".

  On ZFS, SEEK_HOLE waits for a file with unwritten changes to be synced
  (a transaction group, up to a few seconds) before answering.  Both tools
  probe the same files, so both pay that for files being written during
  the backup; skipping such files, or taking the mark from the parent
  snapshot, would make the result depend on timing.
- **S4 Sparse restore.**  A file is restored sparse if and only if it is
  marked `unix.sparse` or `--sparse` was given (rustic-bko: `--sparse
  by-content`; neither tool has a way to force a marked file dense), and it
  goes into a new, empty file: nothing was at its target path when the
  restore queued it, or something other than a regular file, which restic
  always replaces with a new file.  A file restored sparse is sized with
  `ftruncate`, without preallocation, and then each of its chunks is cut
  where the blocks of B bytes, aligned to the file offset, begin: each
  piece of the chunk within one block that is all zeros is left unwritten,
  and every other piece is written as it is, never anything outside the
  chunk (the rest of such a block is another chunk's).  The file is new
  and sized, so bytes never written read as zeros: a block is allocated
  only if some chunk puts a byte other than zero in it.  B is the target
  file system's block size (`fstatfs`'s or `fstatvfs`'s `f_bsize`: 4096 on
  ext4, XFS and tmpfs as made by default, 512 on bcachefs formatted with
  `block_size` 512 and on FreeBSD's ZFS, 1024 on ext2/3/4 and XFS with
  1 KiB blocks, the record size on ZFS on Linux and illumos), else the
  file's `st_blksize`, and at least 512; 4096 when neither is known (and
  on Windows).  A file restored sparse so takes no more blocks than the
  source's when the source's holes are aligned to B, but for the file
  system's own (extent trees and the like); on bcachefs with 512-byte
  blocks that keeps holes of 512 bytes (`cp --sparse=always` makes them).
  Until round 23 B was at least 4096, and such a file came back dense
  where its holes were all smaller.  A B smaller than the file system
  can make a hole of (FreeBSD's ZFS reports 512, OpenBSD's FFS its
  fragment) only cuts the chunks into more writes, not the blocks they
  take: about 60 times as many writes for a disk image of an ext4 file
  system (52,000 for 3 GiB, against 860 at 4096), 3 times as many for
  executables; the file system makes every block with data whole.  Should such a file turn out
  to have data when it is opened (a race), it is truncated to 0 first, so
  that no hole sits over old bytes.  Before this rule, only each chunk's
  longest run of zeros at the start was left as a hole; a first version of
  it wrote the partial blocks at each chunk's ends, zeros or not.
- **S5 Dense restore.**  Every other file is fully allocated.  A new file is
  preallocated to its full length when it is first sized, where the OS can
  (Linux `fallocate(fd, 0, 0, size)`, macOS `F_PREALLOCATE`; elsewhere
  nothing), and then every byte, zero chunks included, is written.  Not on
  btrfs, though, but for a no-copy-on-write file (`FS_NOCOW_FL`, `C`: a
  swap file), and never on bcachefs, where the file is only sized
  (`ftruncate`): neither compresses what `fallocate` allocated, so a
  restore onto a compressing mount (`compress=zstd`) would need every
  file's full size, and might not fit where the source did (Omarchy: 13.4
  GiB into a 14 GiB btrfs).  A NOCOW file isn't compressed anyway, and a
  new one gets its flag while it is still empty, before it is sized (see
  the file flags above); bcachefs's no-copy-on-write is an inode option,
  not a file flag, and it has no swap files.  A new file still gets every
  byte, so it has no holes either way; one written into keeps any hole
  that a chunk of zeros didn't need writing over.  The local backend's
  repository files (packs, indexes), which stock restic preallocates too,
  are only sized there as well: encrypted, they don't compress anyway.  An
  existing file that is written into is truncated if it is longer, then
  preallocated the same way.  An existing file left as it is, because its
  contents are right, is preallocated on Linux if the snapshot is from
  BackOtter, the file is not restored sparse by S4's first condition
  (marked, or `--sparse`) and it has holes by S3 (decided as a backup
  decides them, the file opened read-only: its blocks, SEEK_HOLE and,
  where the blocks cover the size, FIEMAP, so a hole the extent tree's
  blocks hide is filled too, since 0.20.0+backotter.3, though not on a
  file system without FIEMAP, unprobed as above; never on ZFS,
  where `fallocate` allocates nothing, nor where nothing is to be
  allocated, as above: btrfs but for a NOCOW file, bcachefs): that fills
  the holes of a swap file left by an interrupted restore.  Only then is the file
  opened for writing, so an unchanged file gets no close-write event
  (Syncthing, indexers, antivirus) and a running program's file no
  `ETXTBSY`.  A file that got blocks so is reported as updated, not
  unchanged; `--dry-run` reports what would be.  A failure (`ENOSPC`) is a
  warning ("PATH: holes not filled: ..."), and the restore's exit status
  is that of other metadata warnings (0); the file is looked at again
  after it, and reported as updated if its blocks grew all the same (ext4
  and XFS keep what `fallocate` allocated before it ran out of space).  A
  file system that can't
  preallocate (`EOPNOTSUPP`) is nothing to do.  A stock snapshot doesn't
  say which files had holes, so there such a file keeps its holes, as in
  stock restic.  Holes are filled on Linux only, by both tools.  On macOS
  neither fills them: `F_PREALLOCATE` (`F_PEOFPOSMODE`) only allocates
  past the end of file, not in the holes inside it, and the only other way
  is writing zeros into each hole, which would write into a file whose
  contents already match; such a file keeps its holes there, as in stock
  restic.  The BSDs and illumos have no such call either.
- **S6 Casefolding (`FS_CASEFOLD_FL`, chattr's F) is set at creation.**  On
  Linux, every directory the restore creates, and every existing one that is
  still empty when the restore reaches it, gets its F made to match its
  node's before anything goes in: set when the node has it, cleared (an F
  inherited from the parent) when it doesn't and the snapshot is from
  BackOtter.  In another snapshot a node without flags leaves the F the
  directory inherited, as stock restic does.  That takes one open and
  `FS_IOC_GETFLAGS`, and `FS_IOC_SETFLAGS` only when F differs; a file system
  without inode flags or casefolding is left alone, silently.  This covers
  the target of `ID:subfolder` when it is new or fresh (its node is the
  subfolder's; casefolding only while it is empty) and the
  unselected parents of `--include`d entries, which are created with their
  nodes' F.  A whole-snapshot restore's target, which has no node, is left
  as it is.  The late flag pass (S7) never touches F: if a directory's F
  still differs from its node's at the end (it had entries, or the file
  system can't casefold), restic warns "casefolding (F) not restored on
  PATH: directory not empty or not supported", once per directory.  That is
  a warning, not an error.  On bcachefs the same directories (those created,
  or found empty) get their own options then too, before anything goes in:
  their `bcachefs.*` extended attributes (those `--include-xattr` and
  `--exclude-xattr` select) and their project ID, 0 where the node has
  none in a snapshot from BackOtter (in another, the inherited one stays).  bcachefs passes a directory's options only to entries created
  after they are set, so set at the end with the other metadata the
  entries would lose the compression, replicas, targets or nocow they
  inherited, and get their project ID as their own.  Errors there are
  silent: the directory's metadata at the end sets again each that isn't
  right, and reports them.  That pass, as every restore of extended
  attributes, leaves one the file has already with its node's value alone,
  as rustic-bko does: bcachefs refuses `bcachefs.casefold` on a directory
  with entries (`ENOTEMPTY`), even the value it has.  Where
  `bcachefs.casefold` still has to change on a directory with entries (an
  existing one, restored over), that refusal, setting or removing it, is a
  warning, "casefolding (bcachefs.casefold) not restored on PATH:
  directory not empty", as for F, not an error.  As rustic-bko does.
- **S7 Late inode flags on Linux.**  After everything else, each file's kept
  flags but F are set to its node's, keeping the file system's own flags and
  F as they are; when that changes nothing, there is no `FS_IOC_SETFLAGS`
  call at all.  On btrfs every `FS_IOC_SETFLAGS` rewrites the
  `btrfs.compression` property (zstd and lzo become zlib, and "no" goes), so
  for a file with a `btrfs.compression` extended attribute that the restore
  sets: the flags but immutable and append-only are set first, then the
  attribute again, then immutable and append-only through
  `FS_IOC_FSSETXATTR`, which leaves the property alone (checked on Linux
  6.12).
- **S8 Project IDs (`linux.project_id`).**  Backup reads the project ID
  through the descriptor opened for the flags, and stores it only when it
  isn't 0.  Restore sets it before the inode flags (an immutable file refuses
  a new one), and not when it is equal already; an explicit 0 does nothing.
  Symlinks, FIFOs, sockets and devices get no project ID either way: they
  can't be opened for `FS_IOC_FSGETXATTR` without following them or side
  effects (Linux 6.17's `file_getattr(2)` could, but is too new to rely on).
- **S9 Malformed values.**  A value of `linux.inode_flags`,
  `linux.project_id`, `linux.zfs_dos_flags`, `linux.fat_attrs`,
  `linux.xfs_options`, `unix.sparse`,
  `unix.birthtime` or a `*.file_flags` attribute that can't be decoded gets
  one warning per attribute per restore, and is ignored.  It is not an
  error.  (restic does the same for `illumos.owner_sid`,
  `illumos.group_sid`, `illumos.xattr_meta`, `illumos.zfs_project`,
  `freebsd.zfs_project` and `illumos.unread_size`.)
- **S10 Unsupported versus failed.**  When the target file system refuses an
  inode flag, file flag, ZFS DOS flag, FAT attribute, XFS option, F or
  project ID with `ENOTTY`, `EOPNOTSUPP`/`ENOTSUP` or `EINVAL` (it lacks
  them), or isn't ZFS for ZFS DOS flags, FAT for FAT attributes or XFS for
  XFS options, restic warns once per attribute and refused bits, naming the
  first file, and gives the number of files at the end; the restore still
  exits 0.  On FreeBSD, OpenBSD, NetBSD, DragonFly and illumos the same
  goes for their file flags.  ACLs and extended attributes the file system
  can't hold (`EOPNOTSUPP`/`ENOTSUP`; on illumos an NFSv4 ACL refused with
  `ENOSYS` too, by tmpfs and UFS) get one warning per file, naming each,
  and the restore exits 0 as well.  Any other failure (`EPERM`, `EDQUOT`,
  `EIO`, ...; but see S2 for a restore not running as root) is an error,
  and restic exits 1; rustic-bko warns about each and, as upstream rustic,
  exits 0, unless given `--strict-exit` (`RUSTIC_STRICT_EXIT`,
  `strict-exit = true` in `[global]`): then it counts the same failures,
  special files it can't make and entries `--delete` can't remove
  included, and exits 1 as well, as it exits 3 for an incomplete backup
  and 130 when interrupted.  Without that option, the exit status is the
  one difference left between the tools.  A file whose contents can't be
  written (one that can't be opened for writing) is an error in both:
  restic exits 1, and rustic-bko, which panicked there, reports each such
  file once, restores everything else, and exits 1.
- **S11 Opening files for metadata.**  Regular files and directories are
  opened with `O_RDONLY|O_NOFOLLOW|O_NONBLOCK|O_NOCTTY|O_CLOEXEC` (and
  `O_DIRECTORY` for directories) and checked with `fstat`: a file of another
  type than its node's gets no ioctls, nor, at backup, one that isn't the
  inode the lstat saw.
- **S12 Backup doesn't read holes.**  A regular file marked sparse (S3)
  on a system with the SEEK_HOLE probe (Linux and Android, FreeBSD, macOS,
  illumos) is read by its data extents: from the current offset,
  `lseek(SEEK_DATA)` finds the next data and `lseek(SEEK_HOLE)` its end,
  only the data is read (`pread(2)`), and the chunker is given zeros for
  the holes without reading them, never past the size `fstat` gave before
  `SEEK_DATA`.  `ENXIO` from `SEEK_DATA` means a hole up to the end of file
  (the size `fstat` gives before `SEEK_DATA`, or after it if smaller, so
  that data appended meanwhile isn't taken for a hole) only if `SEEK_HOLE`
  finds the hole where the reader is (macOS answers `ENXIO` to both at
  every offset of a file its file system compresses); else the reader is at
  the end, or the rest is read plainly.  Any other `lseek` error,
  `SEEK_HOLE` at or before where the reader is, and every file elsewhere,
  is read plainly from there on, up to whatever end of file a read finds.
  On JFS and nilfs2 (S3), SEEK_HOLE gives the size, so a file there is
  read whole, holes and all.
  The bytes the chunker gets are exactly those plain reading gives, so
  chunks, blob IDs, trees and snapshots are bit-for-bit what they were
  before this rule.  A file that grows or shrinks while it is read gives
  what plain reading would: a hole ends at the size `fstat` gives for each
  buffer of its zeros, and from a size the file shrank below it is read
  plainly, to its end of file.  A hole already found gives zeros even if
  data was written there since (as if it had been read before the write):
  no error, no torn chunk.  Each all-zero chunk (holes give many, all of
  the chunker's minimum size), of any file, is hashed once per file and
  length: the same bytes give the same ID.  The rolling hash isn't skipped
  over long zero runs: all-zero data already gives a boundary at the
  chunker's minimum size, with no rolling over its bytes.  Should a file
  system misreport its holes (`SEEK_DATA` calling data a hole), the
  snapshot would have zeros there, as `cp` and every other hole-aware
  reader would.

## Building

    ./build-backotter.sh [GOOS/GOARCH ...]
    # default: linux/amd64 freebsd/amd64 netbsd/amd64 dragonfly/amd64

Builds without the `selfupdate` tag, so there is no `self-update` command to
replace this build with stock restic.  Binaries go to `dist/`, named
`restic-backotter-VERSION-GOOS-GOARCH`, and `dist/restic-commit` says what
they were built from: the commit (`RESTIC_COMMIT` names it for a copy of the
tree without `.git`, and a tree with changes says so), a digest of the Go
sources (every `.go` file, `go.mod` and `go.sum`, by path and content), Go's
version, and when and where.  The digest tells a build made from a stale
copy of the tree, whatever `RESTIC_COMMIT` says:

    ./build-backotter.sh --source-digest    # in the checkout; needs no Go

## Moving to a new restic release

    git fetch upstream --tags
    git rebase --onto vNEW vOLD backotter
    # set internal/global/global.go's Version to "NEW+backotter.1"
    git push --force-with-lease origin backotter

The last move, from v0.19.1 to v0.20.0 (2026-11-22, Go 1.26.10 as
v0.20.0's go.mod asks), dropped the cherry-picks below (all in v0.20.0)
and this branch's own fix for a changed hard-linked file (upstream's
c4f9e5060 does the same), and took upstream's `--ownership-by-name`
fallback (5cda063cb) for the one this branch had.  What upstream moved
under the patches: `PreallocateFile` and `TempFile` went to
`internal/fileio` (the btrfs/bcachefs allocation rule, S5, is now
`internal/fileio/fsalloc`, used by it and by `fs.FillHoles`); the file
saver reads through `restic.Chunker` (a file with holes is read through
`fs.SkipHoles`, as before); the restorer's progress actions are its own
(`restorer.ActionFile*`), and its zero chunk no longer decides sparseness
here (`newFileRestorer` ignores it); `fs.Local` and `archiver.ToNoder`
are unexported (`fs.NewLocal()`).

## Upstream fixes between releases

Bugfixes upstream has merged but not yet released are cherry-picked onto
`backotter` with `git cherry-pick -x` (the message names the upstream
commit) and bump the `+backotter.N` suffix only.  The next release's rebase
drops them, since the tag already holds them.  Taken so far, onto v0.20.0:
none.  Onto v0.19.1 (all in v0.20.0, dropped by its rebase): 8baffc402
(#21977), ba802d42b (#22007), 9a0b9e0eb (#22163), 9da3b87b0 (#22100),
bba1b6808.

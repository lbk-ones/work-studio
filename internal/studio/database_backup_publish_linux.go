package studio

import "golang.org/x/sys/unix"

func (o *backupOutput) publishExclusive() error {
	dir, err := o.root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	fd := int(dir.Fd())
	err = unix.Renameat2(fd, o.part, fd, o.name, unix.RENAME_NOREPLACE)
	if err == unix.ENOSYS || err == unix.EINVAL || err == unix.EOPNOTSUPP {
		return o.root.Link(o.part, o.name)
	}
	return err
}

# Docs impact

The 2.8.1 rollback change affected only the snosi system image service: it added a flush of the filesystem at `/boot` before confirming the requested order and advised a normal restart if that flush failed. The public guide's extension rollback and separate manual `bootc rollback` instructions still apply.

# Copyright 2026 Sharon Aicler <saichler@gmail.com>
# Copyright The nl6 Authors
# SPDX-License-Identifier: Apache-2.0

sudo ulimit -Sn 10000000 # soft limit
sudo ulimit -Hn 10000000 # hard limit


sudo prlimit --nofile=5000000:5000000 ./start_all_devices.sh

package register

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"sort"
	"strconv"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

type Db struct {
	Db *gorm.DB
}

type MParticipant struct {
	gorm.Model
	Chksum string
	Participant
}

type MConfigDetails struct {
	gorm.Model
	ConfigDetails
}

func CreateDb() *Db {
	self := &Db{}
	return self
}

func (self *Db) Init() error {
	var err error
	self.Db, err = gorm.Open(sqlite.Open("register.db"), &gorm.Config{})
	if err != nil {
		G.logger.Println(err)
		return err
	}
	if err = self.Db.AutoMigrate(&MParticipant{}); err != nil {
		G.logger.Println(err)
		return err
	}
	if err = self.Db.AutoMigrate(&MConfigDetails{}); err != nil {
		G.logger.Println(err)
		return err
	}
	return nil
}

func (self *Db) ParticipantChksum(participant *Participant) (string, error) {
	hash := fnv.New64()
	if _, err := hash.Write([]byte(participant.Name)); err != nil {
		G.logger.Println(err)
		return "", err
	}
	if _, err := hash.Write([]byte(participant.Email)); err != nil {
		G.logger.Println(err)
		return "", err
	}
	if _, err := hash.Write([]byte(participant.Mobile)); err != nil {
		G.logger.Println(err)
		return "", err
	}
	chksum := hex.EncodeToString(hash.Sum(nil))
	return chksum, nil
}

func GenerateSecret() (string, error) {
	secretbytes := make([]byte, 16)
	if _, err := rand.Read(secretbytes); err != nil {
		G.logger.Println(err)
		return "", err
	}
	return hex.EncodeToString(secretbytes), nil
}

func (self *Db) ParticipantWrite(participant *Participant, openedtime int64) (string, string, bool, error) {
	chksum, err := self.ParticipantChksum(participant)
	if err != nil {
		G.logger.Println(err)
		return "", "", false, err
	}

	ctx := context.Background()
	records := gorm.G[MParticipant](self.Db).Where("chksum = ? and registered_time_micro >= ? and secret <> ?", chksum, openedtime, "")
	count, err := records.Count(ctx, "")
	if err != nil {
		G.logger.Println(err)
		return "", "", false, err
	}
	if count > 0 {
		existing, err := gorm.G[MParticipant](self.Db).Where("chksum = ? and registered_time_micro >= ? and secret <> ?", chksum, openedtime, "").First(ctx)
		if err != nil {
			G.logger.Println(err)
			return "", "", false, err
		}
		participant.Secret = existing.Secret

		affectedrows, err := records.Updates(ctx, MParticipant{Chksum: chksum, Participant: *participant})
		if err != nil {
			G.logger.Println(err)
			return "", "", false, err
		}
		if int(count) != affectedrows {
			err := errors.New(fmt.Sprint("count(", count, ") is not equal to affected rows(", affectedrows, ")"))
			G.logger.Println(err)
			return "", "", false, err
		}
		// The update path preserves the secret server-side (so the
		// participant's existing URL and QR keep working) but never
		// returns it: anyone who can reproduce the name+email+mobile
		// triple must not be handed the victim's capability.
		return chksum, "", false, nil
	}

	secret, err := GenerateSecret()
	if err != nil {
		G.logger.Println(err)
		return "", "", false, err
	}
	participant.Secret = secret
	if err := gorm.G[MParticipant](self.Db).Create(ctx, &MParticipant{Chksum: chksum, Participant: *participant}); err != nil {
		G.logger.Println(err)
		return "", "", false, err
	}
	return chksum, secret, true, nil
}

func (self *Db) ParticipantRead(chksum string, openedtime int64) (*Participant, error) {
	if len(chksum) <= 0 {
		err := errors.New("Empty chksum")
		G.logger.Println(err)
		return nil, err
	}

	ctx := context.Background()
	mparticipant, err := gorm.G[MParticipant](self.Db).Where("chksum = ? and registered_time_micro >= ? and secret <> ?", chksum, openedtime, "").First(ctx)
	if err != nil {
		G.logger.Println(err)
		return nil, err
	}
	return &mparticipant.Participant, nil
}

func (self *Db) ParticipantDelete(chksum string, secret string) error {
	if len(chksum) <= 0 || len(secret) <= 0 {
		err := errors.New("Invalid secret")
		G.logger.Println(err)
		return err
	}

	ctx := context.Background()
	affectedrows, err := gorm.G[MParticipant](self.Db).Where("chksum = ? and secret = ?", chksum, secret).Delete(ctx)
	if err != nil {
		G.logger.Println(err)
		return err
	}
	if affectedrows != 1 {
		err := errors.New("Invalid secret")
		G.logger.Println(err)
		return err
	}
	return nil
}

func (self *Db) ParticipantCount(openedtime int64) (int64, error) {
	ctx := context.Background()
	count, err := gorm.G[MParticipant](self.Db).Where("registered_time_micro >= ?", openedtime).Count(ctx, "")
	if err != nil {
		G.logger.Println(err)
		return 0, err
	}
	return count, nil
}

func (self *Db) LastRegisteredTime() (int64, error) {
	ctx := context.Background()
	row, err := gorm.G[MParticipant](self.Db).Order("registered_time_micro desc").First(ctx)
	if err != nil {
		G.logger.Println(err)
		return 0, err
	}
	return row.RegisteredTimeMicro, nil
}

func (self *Db) ParticipantCsv(fromtime int64, ignorelist []string) ([]byte, error) {
	ctx := context.Background()
	mparticipants, err := gorm.G[MParticipant](self.Db).Where("registered_time_micro >= ?", fromtime).Find(ctx)
	if err != nil {
		G.logger.Println(err)
		return nil, err
	}

	csvbuffer := bytes.NewBuffer(nil)
	csvwriter := csv.NewWriter(csvbuffer)
	headers := []string{}
	csvignore := append(append([]string{}, ignorelist...), "Secret")
	for index, mparticipant := range mparticipants {
		participant := &mparticipant.Participant
		participantmap := StructToMap(participant, csvignore)
		if len(headers) <= 0 {
			for header, _ := range participantmap {
				headers = append(headers, header)
			}
			sort.Strings(headers)
			csvheaders := append(append([]string{}, "S.No"), headers...)
			csvwriter.Write(csvheaders)
		}
		values := []string{strconv.FormatUint(uint64(index+1), 10)}
		for _, header := range headers {
			values = append(values, participantmap[header])
		}
		csvwriter.Write(values)
		csvwriter.Flush()
	}
	return csvbuffer.Bytes(), nil
}

func (self *Db) ConfigDetailsWrite(configdetails *ConfigDetails) error {
	ctx := context.Background()
	_, err := gorm.G[MConfigDetails](self.Db).Where("1 = 1").Delete(ctx)
	if err != nil {
		G.logger.Println(err)
		return err
	}
	if err := gorm.G[MConfigDetails](self.Db).Create(ctx, &MConfigDetails{ConfigDetails: *configdetails}); err != nil {
		G.logger.Println(err)
		return err
	}
	return nil
}

func (self *Db) ConfigDetailsRead() (*ConfigDetails, error) {
	ctx := context.Background()
	mconfigdetails, err := gorm.G[MConfigDetails](self.Db).First(ctx)
	if err != nil {
		G.logger.Println(err)
		return nil, err
	}
	return &mconfigdetails.ConfigDetails, nil
}

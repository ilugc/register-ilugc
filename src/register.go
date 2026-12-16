package register

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/gob"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type AuthToken struct {
	Now      time.Time
	Rand     string
	FromTime string
}

type Register struct {
	Config    *Config
	Server    *http.Server
	Db        *Db
	Qr        *Qr
	AuthToken map[string]*AuthToken
}

func CreateRegister(config *Config) *Register {
	self := &Register{}

	self.Config = config
	if self.Config == nil {
		self.Config = CreateConfig("")
		self.Config.Init()
	}

	self.Server = &http.Server{
		Addr: self.Config.Hostport,
	}

	self.Db = CreateDb()
	self.Qr = CreateQr()
	self.AuthToken = make(map[string]*AuthToken)
	return self
}

func (self *Register) Init() error {
	if err := self.Db.Init(); err != nil {
		G.logger.Println(err)
		return err
	}

	if err := self.Qr.Init(); err != nil {
		G.logger.Println(err)
		return err
	}

	if len(self.Config.Static) <= 0 {
		staticpath, err := GetStaticPath()
		if err != nil {
			G.logger.Println(err)
			return err
		}
		G.logger.Println("staticpath:", staticpath)
		self.Config.Static = staticpath
	}
	return nil
}

func (self *Register) Close() {
	db, err := self.Db.Db.DB()
	if err != nil {
		G.logger.Println(err)
		return
	}
	if err := db.Close(); err != nil {
		G.logger.Println(err)
	}
}

type ClosedReason int

const (
	Open ClosedReason = iota
	Closed
	MaxReached
)

var ClosedReasonStrings = map[ClosedReason]string{
	Open:       "Open",
	Closed:     "Registration Closed",
	MaxReached: "Maximum participants reached. Wait for someone to unregister",
}

func (self *Register) IsClosed() (ClosedReason, error) {
	if self.Config.StopRegistration == true {
		return Closed, nil
	}

	count, err := self.Db.ParticipantCount(self.Config.OpenedTimeMicro)
	if err != nil {
		G.logger.Println(err)
		return Closed, err
	}
	if self.Config.DefaultMax > 0 &&
		count >= self.Config.DefaultMax {
		return MaxReached, nil
	}
	return Open, nil
}

func (self *Register) CheckAuth(request *http.Request) error {
	username, passwordb64, ok := request.BasicAuth()

	if len(self.Config.AdminUsername) > 0 {
		if ok == false {
			err := errors.New("Invalid Auth")
			G.logger.Println(err)
			return err
		}
		if len(username) <= 0 {
			err := errors.New("Invalid AuthUsername")
			G.logger.Println(err)
			return err
		}

		if self.Config.AdminUsername != username {
			err := errors.New("Invalid AdminUsername")
			G.logger.Println(err)
			return err
		}
	}

	if self.Config.AdminPasswordHash != nil &&
		len(self.Config.AdminPasswordHash) > 0 {
		if ok == false {
			err := errors.New("Invalid Auth")
			G.logger.Println(err)
			return err
		}

		if len(passwordb64) <= 0 {
			err := errors.New("Invalid AdminPassoword")
			G.logger.Println(err)
			return err
		}

		passworddata, err := base64.StdEncoding.DecodeString(passwordb64)
		if err != nil {
			G.logger.Println(err)
			return err
		}
		type PasswordType struct {
			Rand []byte `json:"rand"`
			Diff []int8 `json:"diff"`
		}
		passwordstruct := &PasswordType{}
		if err := json.Unmarshal(passworddata, passwordstruct); err != nil {
			G.logger.Println(err)
			return err
		}

		if len(passwordstruct.Rand) <= 0 ||
			len(passwordstruct.Diff) <= 0 {
			err := errors.New("Invalid AdminPassoword Data")
			G.logger.Println(err)
			return err
		}

		passwordbytes := make([]byte, len(passwordstruct.Diff))
		for index := 0; index < len(passwordstruct.Diff); index++ {
			passwordbytes[index] = byte(int8(passwordstruct.Rand[index]) - passwordstruct.Diff[index])
		}

		if err := self.Config.ComparePassword(passwordbytes); err != nil {
			G.logger.Println(err)
			return err
		}
	}
	return nil
}

func (self *Register) GenAuthToken(fromtime string) (string, error) {
	authtoken := &AuthToken{Now: time.Now().UTC(), Rand: rand.Text(), FromTime: fromtime}
	buffer := bytes.NewBuffer(nil)
	encoder := gob.NewEncoder(buffer)
	if err := encoder.Encode(authtoken); err != nil {
		G.logger.Println(err)
		return "", err
	}
	hash := sha256.Sum256(buffer.Bytes())
	hashstr := hex.EncodeToString(hash[:])
	self.AuthToken[hashstr] = authtoken
	return hashstr, nil
}

func (self *Register) CheckSecret(participant *Participant, secret string) error {
	if len(participant.Secret) == 0 ||
		len(secret) != len(participant.Secret) ||
		subtle.ConstantTimeCompare([]byte(participant.Secret), []byte(secret)) != 1 {
		err := errors.New("Invalid secret")
		G.logger.Println(err)
		return err
	}
	return nil
}

func (self *Register) Run() error {
	defer self.Close()

	http.HandleFunc("/{$}", func(response http.ResponseWriter, request *http.Request) {
		tmpl := template.Must(template.ParseFiles(self.Config.Static+"/index.tmpl",
			self.Config.Static+"/sourcecode.tmpl",
			self.Config.Static+"/head.tmpl"))
		type IndexResp struct {
			IsClosed           bool
			ClosedReasonString string
		}
		closedreason, err := self.IsClosed()
		if err != nil {
			G.logger.Println(err)
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
		indexresp := &IndexResp{IsClosed: closedreason != Open, ClosedReasonString: ClosedReasonStrings[closedreason]}
		if err := tmpl.Execute(response, indexresp); err != nil {
			G.logger.Println(err)
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
	})

	http.HandleFunc("/register/", func(response http.ResponseWriter, request *http.Request) {
		if request.Method != "POST" {
			err := errors.New("request must be POST")
			G.logger.Println(err)
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}

		closedreason, err := self.IsClosed()
		if err != nil {
			G.logger.Println(err)
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
		if closedreason != Open {
			err := errors.New(ClosedReasonStrings[closedreason])
			G.logger.Println(err)
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}

		data, err := io.ReadAll(request.Body)
		if err != nil {
			G.logger.Println(err)
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
		body := make(map[string]any)
		if err := json.Unmarshal(data, &body); err != nil {
			G.logger.Println(err)
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}

		now := time.Now().UTC()
		participant := &Participant{
			RegisteredTimeMicro: now.UnixMicro(),
			RegisteredTime:      now.Format(time.RFC3339),
			Name:                body["name"].(string),
			Email:               body["email"].(string),
			Mobile:              body["mobile"].(string),
			Org:                 body["org"].(string),
			Place:               body["place"].(string),
			QrCode:              nil,
		}

		chksum, secret, created, err := self.Db.ParticipantWrite(participant, self.Config.OpenedTimeMicro)
		if err != nil {
			G.logger.Println(err)
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
		if !created {
			secret = ""
		}

		type RegisterResp struct {
			Chksum string `json:"chksum"`
			Secret string `json:"secret"`
		}
		respbody, err := json.Marshal(&RegisterResp{Chksum: chksum, Secret: secret})
		if err != nil {
			G.logger.Println(err)
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}

		response.Write(respbody)
	})

	http.HandleFunc("/participant/{chksum}/{secret}/", func(response http.ResponseWriter, request *http.Request) {
		chksum := request.PathValue("chksum")
		secret := request.PathValue("secret")
		participant, err := self.Db.ParticipantRead(chksum, self.Config.OpenedTimeMicro)
		if err != nil {
			G.logger.Println(err)
			http.NotFound(response, request)
			return
		}
		if err := self.CheckSecret(participant, secret); err != nil {
			G.logger.Println(err)
			http.NotFound(response, request)
			return
		}

		participantmap := StructToMap(participant, []string{"RegisteredTimeMicro", "Secret"})
		type ParticipantResp struct {
			ParticipantMap map[string]string
			ParticipantUrl string
			QrCodeUrl      string
			UnregisterUrl  string
		}
		participantresp := &ParticipantResp{ParticipantMap: participantmap,
			ParticipantUrl: "/participant/" + chksum + "/" + secret,
			QrCodeUrl:      "/qr/" + chksum + "/" + secret,
			UnregisterUrl:  "/delete/" + chksum + "/" + secret}
		tmpl := template.Must(template.ParseFiles(self.Config.Static+"/participant.tmpl",
			self.Config.Static+"/sourcecode.tmpl",
			self.Config.Static+"/head.tmpl"))
		if err := tmpl.Execute(response, participantresp); err != nil {
			G.logger.Println(err)
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
	})

	http.HandleFunc("/delete/{chksum}/{secret}/", func(response http.ResponseWriter, request *http.Request) {
		chksum := request.PathValue("chksum")
		secret := request.PathValue("secret")
		err := self.Db.ParticipantDelete(chksum, secret)
		if err != nil {
			G.logger.Println(err)
			http.NotFound(response, request)
			return
		}
		tmpl := template.Must(template.ParseFiles(self.Config.Static+"/unregister.tmpl",
			self.Config.Static+"/sourcecode.tmpl",
			self.Config.Static+"/head.tmpl"))
		if err := tmpl.Execute(response, nil); err != nil {
			G.logger.Println(err)
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
	})

	http.HandleFunc("/qr/{chksum}/{secret}/", func(response http.ResponseWriter, request *http.Request) {
		chksum := request.PathValue("chksum")
		secret := request.PathValue("secret")
		participant, err := self.Db.ParticipantRead(chksum, self.Config.OpenedTimeMicro)
		if err != nil {
			G.logger.Println(err)
			http.NotFound(response, request)
			return
		}
		if err := self.CheckSecret(participant, secret); err != nil {
			G.logger.Println(err)
			http.NotFound(response, request)
			return
		}
		qrbuffer, err := self.Qr.Gen(self.Config.Domain + "/participant/" + chksum + "/" + secret)
		if err != nil {
			G.logger.Println(err)
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
		response.Header().Set("Content-Type", "image/png")
		response.Write(qrbuffer.Bytes())
	})

	http.HandleFunc("/config/", func(response http.ResponseWriter, request *http.Request) {
		if request.Method != "POST" {
			config := *(self.Config)
			if len(config.OpenedTime) <= 0 {
				config.OpenedTime = time.Now().UTC().Format(time.RFC3339) + " (current time)"
				if config.OpenedTimeMicro > 0 {
					config.OpenedTime = time.UnixMicro(config.OpenedTimeMicro).Format(time.RFC3339)
				}
			}
			configmap := StructToMap(config, []string{"Filename", "Hostport", "Static", "OpenedTime", "OpenedTimeMicro", "AdminUsername", "AdminPassword"})
			count, err := self.Db.ParticipantCount(self.Config.OpenedTimeMicro)
			if err != nil {
				G.logger.Println(err)
				return
			}
			configmap["DefaultMax"] += " (" + strconv.FormatInt(count, 10) + ")"
			tmpl := template.Must(template.ParseFiles(self.Config.Static+"/config.tmpl",
				self.Config.Static+"/admin.tmpl",
				self.Config.Static+"/sourcecode.tmpl",
				self.Config.Static+"/head.tmpl"))
			if err := tmpl.Execute(response, configmap); err != nil {
				G.logger.Println(err)
				http.Error(response, err.Error(), http.StatusBadRequest)
			}
			return
		}

		data, err := io.ReadAll(request.Body)
		if err != nil {
			G.logger.Println(err)
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
		body := make(map[string]any)
		if err := json.Unmarshal(data, &body); err != nil {
			G.logger.Println(err)
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
		if err := self.CheckAuth(request); err != nil {
			G.logger.Println(err)
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}

		stopRegOrig := self.Config.StopRegistration
		StructSetFromMap(self.Config, body, []string{})
		if stopRegOrig != self.Config.StopRegistration {
			self.Config.OpenedTime = ""
			self.Config.OpenedTimeMicro = 0
			lastregisteredtime, _ := self.Db.LastRegisteredTime()
			if lastregisteredtime > 0 {
				self.Config.OpenedTimeMicro = lastregisteredtime + 1
			}
		}

		if err := self.Config.WriteConfigDetails(); err != nil {
			G.logger.Println(err)
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
		response.Write([]byte("Config Updated"))
	})

	http.HandleFunc("/csv/", func(response http.ResponseWriter, request *http.Request) {
		if request.Method != "POST" {
			path := strings.SplitN(request.URL.Path, "/", 4)
			hashdata := path[2]
			if len(hashdata) <= 0 {
				tmpl := template.Must(template.ParseFiles(self.Config.Static+"/csv.tmpl",
					self.Config.Static+"/admin.tmpl",
					self.Config.Static+"/sourcecode.tmpl",
					self.Config.Static+"/head.tmpl"))
				if err := tmpl.Execute(response, time.Now().UTC().Format(time.RFC3339)); err != nil {
					G.logger.Println(err)
					http.Error(response, err.Error(), http.StatusBadRequest)
				}
				return
			}
			authtoken, ok := self.AuthToken[hashdata]
			if ok == false {
				err := errors.New("No Auth Token")
				G.logger.Println(err)
				http.Error(response, err.Error(), http.StatusBadRequest)
				return
			}
			delete(self.AuthToken, hashdata)

			if time.Now().UTC().Sub(authtoken.Now).Seconds() > 30 {
				err := errors.New("Invalid Auth Token")
				G.logger.Println(err)
				http.Error(response, err.Error(), http.StatusBadRequest)
				return
			}

			var fromtimemicro int64
			if len(authtoken.FromTime) > 0 {
				fromtime, err := time.Parse(time.RFC3339, authtoken.FromTime)
				if err != nil {
					G.logger.Println(err)
					http.Error(response, err.Error(), http.StatusBadRequest)
					return
				}
				fromtimemicro = fromtime.UnixMicro()
			}

			data, err := self.Db.ParticipantCsv(fromtimemicro, []string{"RegisteredTimeMicro", "Secret"})
			if err != nil {
				G.logger.Println(err)
				http.Error(response, err.Error(), http.StatusBadRequest)
				return
			}
			response.Header().Set("Content-Type", "text/csv")
			response.Header().Set("Content-Disposition", "attachment; filename=\"participants.csv\"")
			response.Write(data)
			return
		}

		if err := self.CheckAuth(request); err != nil {
			G.logger.Println(err)
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}

		data, err := io.ReadAll(request.Body)
		if err != nil {
			G.logger.Println(err)
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
		body := make(map[string]any)
		if err := json.Unmarshal(data, &body); err != nil {
			G.logger.Println(err)
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
		fromtime := ""
		if fromtimestr, exists := body["fromtime"].(string); exists != false {
			fromtime = fromtimestr
		}

		hash, err := self.GenAuthToken(fromtime)
		if err != nil {
			G.logger.Println(err)
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
		type CsvResp struct {
			Hash string `json:"hash"`
		}
		respbody, err := json.Marshal(&CsvResp{Hash: hash})
		if err != nil {
			G.logger.Println(err)
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
		response.Write(respbody)
	})

	http.HandleFunc("/", func(response http.ResponseWriter, request *http.Request) {
		http.ServeFile(response, request, fmt.Sprint(self.Config.Static, request.URL.Path))
	})

	go func() {
		if err := self.Server.ListenAndServe(); err != nil {
			G.logger.Println(err)
			return
		}
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	G.logger.Println("Received Sinal", <-sig)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := self.Server.Shutdown(ctx); err != nil {
		G.logger.Println(err)
		return err
	}
	return nil
}
